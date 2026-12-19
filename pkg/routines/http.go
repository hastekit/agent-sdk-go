package routines

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/hastekit/agent-sdk-go/pkg/principal"
)

type HTTPConfig struct {
	// Scheduler optionally exposes status and POST /routines/{id}/run.
	// Run must be active in this process to accept manual runs.
	Scheduler Scheduler
	// PrincipalResolver names who a request acts for. Routines live in the
	// principal's namespace ("default" when it names none, or without a
	// resolver), and one it creates or redefines acts for them. An error
	// refuses the request.
	PrincipalResolver func(*http.Request) (principal.Principal, error)
	MaxBodyBytes      int64
}

// NewHTTPHandler exposes /routines and /routines/{id}, plus POST
// /routines/{id}/pause and /resume, and GET /routines/agents. With a scheduler,
// POST /routines/{id}/run durably queues a manual run and returns 202 with its ID;
// POST /routines/{id}/stop stops the running occurrence (409 when none runs).
// With the local scheduler both need it running in this process; the Redis
// scheduler takes them from any process. Mount behind the
// application's authentication middleware. A namespace is not authentication.
func NewHTTPHandler(service *Service, config HTTPConfig) http.Handler {
	if config.MaxBodyBytes <= 0 {
		config.MaxBodyBytes = 1 << 20
	}
	mux := http.NewServeMux()
	wrapAs := func(fn func(http.ResponseWriter, *http.Request, string, principal.Principal)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var who principal.Principal
			if config.PrincipalResolver != nil {
				var err error
				if who, err = config.PrincipalResolver(r); err != nil {
					writeJSON(w, 403, map[string]string{"error": "principal access denied"})
					return
				}
			}
			fn(w, r, namespace(who.Namespace), who)
		}
	}
	wrap := func(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
		return wrapAs(func(w http.ResponseWriter, r *http.Request, ns string, _ principal.Principal) { fn(w, r, ns) })
	}
	decode := func(w http.ResponseWriter, r *http.Request, d any) bool {
		r.Body = http.MaxBytesReader(w, r.Body, config.MaxBodyBytes)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(d); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid request body"})
			return false
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			writeJSON(w, 400, map[string]string{"error": "expected one JSON object"})
			return false
		}
		return true
	}
	mux.HandleFunc("GET /routines", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
		v, err := service.List(r.Context(), ns)
		respond(w, 200, v, err)
	}))
	mux.HandleFunc("GET /routines/agents", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
		names := []string{}
		if lister, ok := service.executor.(AgentLister); ok {
			listed, err := lister.AgentNames(r.Context(), namespace(ns))
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": "unable to list agents"})
				return
			}
			names = append(names, listed...)
		}
		writeJSON(w, 200, names)
	}))
	mux.HandleFunc("POST /routines", wrapAs(func(w http.ResponseWriter, r *http.Request, ns string, who principal.Principal) {
		var d Definition
		if !decode(w, r, &d) {
			return
		}
		v, err := service.Create(r.Context(), ns, who, d)
		respond(w, 201, v, err)
	}))
	if config.Scheduler != nil {
		mux.HandleFunc("POST /routines/{id}/run", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
			if _, err := service.Get(r.Context(), ns, r.PathValue("id")); err != nil {
				respond(w, 202, nil, err)
				return
			}
			run, err := config.Scheduler.RunNow(r.Context(), ns, r.PathValue("id"))
			respond(w, http.StatusAccepted, run, err)
		}))
		mux.HandleFunc("POST /routines/{id}/stop", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
			run, err := config.Scheduler.StopRun(r.Context(), ns, r.PathValue("id"))
			respond(w, http.StatusAccepted, run, err)
		}))
		mux.HandleFunc("GET /routines/{id}/status", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
			if _, err := service.Get(r.Context(), ns, r.PathValue("id")); err != nil {
				respond(w, 200, nil, err)
				return
			}
			state, err := config.Scheduler.Status(r.Context(), ns, r.PathValue("id"))
			respond(w, 200, state, err)
		}))
	}
	mux.HandleFunc("GET /routines/{id}", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
		v, err := service.Get(r.Context(), ns, r.PathValue("id"))
		respond(w, 200, v, err)
	}))
	mux.HandleFunc("PUT /routines/{id}", wrapAs(func(w http.ResponseWriter, r *http.Request, ns string, who principal.Principal) {
		var d Definition
		if !decode(w, r, &d) {
			return
		}
		v, err := service.Update(r.Context(), ns, r.PathValue("id"), who, d)
		respond(w, 200, v, err)
	}))
	mux.HandleFunc("DELETE /routines/{id}", wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
		err := service.Delete(r.Context(), ns, r.PathValue("id"))
		respond(w, 204, nil, err)
	}))
	for _, action := range []string{"pause", "resume"} {
		mux.HandleFunc("POST /routines/{id}/"+action, wrap(func(w http.ResponseWriter, r *http.Request, ns string) {
			v, err := service.SetEnabled(r.Context(), ns, r.PathValue("id"), action == "resume")
			respond(w, 200, v, err)
		}))
	}
	return mux
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if status != 204 {
		_ = json.NewEncoder(w).Encode(v)
	}
}
func respond(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		status = 500
		message := "routines storage unavailable"
		switch {
		case errors.Is(err, ErrSchedulerNotRunning):
			status = 503
			message = err.Error()
		case errors.Is(err, ErrNotFound):
			status = 404
			message = err.Error()
		case errors.Is(err, ErrInvalid):
			status = 400
			message = err.Error()
		case errors.Is(err, ErrConflict), errors.Is(err, ErrNotRunning):
			status = 409
			message = err.Error()
		}
		writeJSON(w, status, map[string]string{"error": message})
		return
	}
	writeJSON(w, status, shown(v))
}
