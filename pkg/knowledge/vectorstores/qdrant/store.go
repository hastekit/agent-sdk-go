package qdrant

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/knowledge/vectorstores"
	"github.com/qdrant/go-client/qdrant"
)

const (
	// DefaultHost is the default Qdrant host.
	DefaultHost = "localhost"
	// DefaultPort is the default Qdrant gRPC port.
	DefaultPort = 6334
)

// Store implements knowledge.VectorStore using Qdrant.
// Collection name is passed per call; each knowledge base uses its own collection.
type Store struct {
	client *qdrant.Client
}

// Config configures the Qdrant connection.
type Config struct {
	Host string
	Port int
	// APIKey is optional (e.g. for Qdrant Cloud).
	APIKey string
}

// NewStore creates a new Qdrant-backed vector store.
func NewStore(cfg Config) (*Store, error) {
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	clientCfg := &qdrant.Config{
		Host: cfg.Host,
		Port: cfg.Port,
	}
	if cfg.APIKey != "" {
		clientCfg.APIKey = cfg.APIKey
	}
	client, err := qdrant.NewClient(clientCfg)
	if err != nil {
		return nil, fmt.Errorf("qdrant new client: %w", err)
	}
	return &Store{client: client}, nil
}

// EnsureCollection creates the collection if it does not exist.
func (s *Store) EnsureCollection(ctx context.Context, collectionName string, dimension int) error {
	if dimension <= 0 {
		return fmt.Errorf("vector dimension must be > 0")
	}
	exists, err := s.client.CollectionExists(ctx, collectionName)
	if err != nil {
		return fmt.Errorf("collection exists: %w", err)
	}
	if !exists {
		err = s.client.CreateCollection(ctx, &qdrant.CreateCollection{
			CollectionName: collectionName,
			VectorsConfig: qdrant.NewVectorsConfig(&qdrant.VectorParams{
				Size:     uint64(dimension),
				Distance: qdrant.Distance_Cosine,
			}),
		})
		if err != nil {
			return fmt.Errorf("create collection: %w", err)
		}
	}
	// DeleteVectors and UpsertVectors filter on the original ID. Index it, on
	// existing collections too (creating an index that exists is a no-op), so
	// those filters stay fast and are allowed under Qdrant's strict mode.
	wait := true
	_, err = s.client.CreateFieldIndex(ctx, &qdrant.CreateFieldIndexCollection{
		CollectionName: collectionName,
		Wait:           &wait,
		FieldName:      idPayloadKey,
		FieldType:      qdrant.FieldType_FieldTypeKeyword.Enum(),
	})
	if err != nil {
		return fmt.Errorf("index %q payload: %w", idPayloadKey, err)
	}
	return nil
}

// UpsertVectors inserts or updates vectors with metadata.
//
// The metadata key "id" is reserved: it holds the vector's ID and is set after
// the metadata is copied, so a metadata "id" is overwritten. Metadata values
// may be strings, numbers, bools, nil, and slices or string-keyed maps of
// those; anything else is an error.
//
// Earlier versions derived point IDs differently. Any such point for the same
// ID is deleted after the upsert, so re-indexing a document replaces it rather
// than leaving the old copy, and its old metadata, searchable.
func (s *Store) UpsertVectors(ctx context.Context, collectionName string, ids []string, embeddings [][]float64, metadata []map[string]any) error {
	if len(ids) != len(embeddings) {
		return fmt.Errorf("ids length %d != embeddings length %d", len(ids), len(embeddings))
	}
	if metadata != nil && len(metadata) != len(ids) {
		return fmt.Errorf("metadata length %d != ids length %d", len(metadata), len(ids))
	}
	points := make([]*qdrant.PointStruct, len(ids))
	pointIDs := make([]*qdrant.PointId, len(ids))
	for i := range ids {
		payload := map[string]any{}
		if metadata != nil && i < len(metadata) {
			for k, v := range metadata[i] {
				payload[k] = v
			}
		}
		// Set last so metadata cannot replace it: Search reports this as the
		// result's ID and DeleteVectors matches on it.
		payload[idPayloadKey] = ids[i]
		values, err := qdrant.TryValueMap(normalizePayload(payload))
		if err != nil {
			return fmt.Errorf("metadata for %q: %w", ids[i], err)
		}
		vec32 := float64ToFloat32(embeddings[i])
		pointIDs[i] = stringIDToPointID(ids[i])
		points[i] = &qdrant.PointStruct{
			Id:      pointIDs[i],
			Vectors: qdrant.NewVectors(vec32...),
			Payload: values,
		}
	}
	wait := true
	_, err := s.client.Upsert(ctx, &qdrant.UpsertPoints{
		CollectionName: collectionName,
		Wait:           &wait,
		Points:         points,
	})
	if err != nil {
		return fmt.Errorf("upsert: %w", err)
	}
	// Remove any other point carrying one of these IDs: a copy written under
	// an earlier point-ID scheme. Done after the upsert, so the ID is never
	// missing from the collection in between.
	_, err = s.client.Delete(ctx, &qdrant.DeletePoints{
		CollectionName: collectionName,
		Wait:           &wait,
		Points: qdrant.NewPointsSelectorFilter(&qdrant.Filter{
			Must:    []*qdrant.Condition{qdrant.NewMatchKeywords(idPayloadKey, ids...)},
			MustNot: []*qdrant.Condition{qdrant.NewHasID(pointIDs...)},
		}),
	})
	if err != nil {
		return fmt.Errorf("remove superseded points: %w", err)
	}
	return nil
}

// Search performs a vector similarity search.
func (s *Store) Search(ctx context.Context, collectionName string, queryVector []float64, limit int, filter map[string]any) ([]vectorstores.SearchResult, error) {
	if limit <= 0 {
		limit = 10
	}
	vec32 := float64ToFloat32(queryVector)
	limit64 := uint64(limit)
	req := &qdrant.QueryPoints{
		CollectionName: collectionName,
		Query:          qdrant.NewQueryNearest(qdrant.NewVectorInput(vec32...)),
		Limit:          &limit64,
		WithPayload:    qdrant.NewWithPayload(true),
	}
	if len(filter) > 0 {
		f, err := buildFilter(filter)
		if errors.Is(err, errMatchesNothing) {
			return []vectorstores.SearchResult{}, nil
		}
		if err != nil {
			return nil, err
		}
		req.Filter = f
	}
	points, err := s.client.Query(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("qdrant query: %w", err)
	}
	out := make([]vectorstores.SearchResult, 0, len(points))
	for _, p := range points {
		meta := payloadToMap(p.GetPayload())
		id := ""
		if v, ok := meta[idPayloadKey]; ok {
			if s, ok := v.(string); ok {
				id = s
			}
		}
		if id == "" && p.GetId() != nil {
			id = pointIDToString(p.GetId())
		}
		out = append(out, vectorstores.SearchResult{
			ID:       id,
			Score:    p.GetScore(),
			Metadata: meta,
		})
	}
	return out, nil
}

// DeleteCollection removes the entire collection.
func (s *Store) DeleteCollection(ctx context.Context, collectionName string) error {
	return s.client.DeleteCollection(ctx, collectionName)
}

// DeleteVectors removes specific vectors by ID.
//
// It matches on the original ID stored in each point's payload rather than on
// the derived point ID, so it also removes copies written by earlier versions
// that derived point IDs differently. (Those versions let a metadata "id"
// replace the stored ID; such a point is matched by that metadata value.)
func (s *Store) DeleteVectors(ctx context.Context, collectionName string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	wait := true
	_, err := s.client.Delete(ctx, &qdrant.DeletePoints{
		CollectionName: collectionName,
		Wait:           &wait,
		Points:         qdrant.NewPointsSelectorFilter(&qdrant.Filter{Must: []*qdrant.Condition{qdrant.NewMatchKeywords(idPayloadKey, ids...)}}),
	})
	if err != nil {
		return fmt.Errorf("delete vectors: %w", err)
	}
	return nil
}

// Close closes the Qdrant client.
func (s *Store) Close() error {
	return s.client.Close()
}

var _ vectorstores.VectorStore = (*Store)(nil)

func float64ToFloat32(a []float64) []float32 {
	out := make([]float32, len(a))
	for i := range a {
		out[i] = float32(a[i])
	}
	return out
}

// idPayloadKey holds each point's original string ID in its payload.
const idPayloadKey = "id"

// errMatchesNothing reports a filter that no point can satisfy, such as an
// any-of match over an empty list. Search answers it with no results.
var errMatchesNothing = errors.New("filter matches nothing")

// buildFilter constructs a Qdrant filter from a simple map. Every entry must
// match (AND). A scalar value is an exact match; a list value matches points
// whose field equals any element (OR), which is how an ACL filter such as
// {"allowed_groups": user.Groups} is expressed. Numbers match whether the
// payload stored them as integers or floats (JSON numbers decode to float64).
//
// A value it cannot express is an error, never skipped: silently dropping a
// condition would widen the search, and for a permission filter that leaks
// documents the caller may not see.
func buildFilter(m map[string]any) (*qdrant.Filter, error) {
	if len(m) == 0 {
		return nil, nil
	}
	conditions := make([]*qdrant.Condition, 0, len(m))
	for k, v := range m {
		c, err := matchCondition(k, v)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, c)
	}
	return &qdrant.Filter{Must: conditions}, nil
}

func matchCondition(key string, v any) (*qdrant.Condition, error) {
	switch val := v.(type) {
	case string:
		return qdrant.NewMatch(key, val), nil
	case bool:
		return qdrant.NewMatchBool(key, val), nil
	case []string:
		if len(val) == 0 {
			return nil, errMatchesNothing
		}
		return qdrant.NewMatchKeywords(key, val...), nil
	}
	if n, ok := toFloat64(v); ok {
		return matchNumber(key, n), nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		return matchList(key, rv)
	}
	return nil, fmt.Errorf("qdrant filter %q: unsupported value %v (%T); use a string, bool, number, or a list of strings or numbers", key, v, v)
}

// matchNumber is an exact match as a closed range, which Qdrant applies to
// integer and float payloads alike; an integer match skips float payloads.
func matchNumber(key string, n float64) *qdrant.Condition {
	return qdrant.NewRange(key, &qdrant.Range{Gte: &n, Lte: &n})
}

// matchList handles any slice: all strings become an any-of keyword match,
// all numbers an any-of over exact numeric matches.
func matchList(key string, list reflect.Value) (*qdrant.Condition, error) {
	if list.Len() == 0 {
		return nil, errMatchesNothing
	}
	if _, ok := list.Index(0).Interface().(string); ok {
		keywords := make([]string, list.Len())
		for i := range keywords {
			s, ok := list.Index(i).Interface().(string)
			if !ok {
				return nil, fmt.Errorf("qdrant filter %q: list mixes strings with %T", key, list.Index(i).Interface())
			}
			keywords[i] = s
		}
		return qdrant.NewMatchKeywords(key, keywords...), nil
	}
	anyOf := make([]*qdrant.Condition, list.Len())
	for i := range anyOf {
		item := list.Index(i).Interface()
		n, ok := toFloat64(item)
		if !ok {
			return nil, fmt.Errorf("qdrant filter %q: unsupported list element %v (%T); lists must hold only strings or only numbers", key, item, item)
		}
		anyOf[i] = matchNumber(key, n)
	}
	return qdrant.NewFilterAsCondition(&qdrant.Filter{Should: anyOf}), nil
}

// toFloat64 accepts every Go integer and float type.
func toFloat64(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// normalizePayload converts metadata into the shapes the Qdrant client
// accepts: typed slices ([]string, []int, ...) become []any, string-keyed maps
// become map[string]any, and small integer types widen to int64. Without it
// the client rejects, say, the []string a group ACL is naturally held in.
func normalizePayload(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeValue(v)
	}
	return out
}

func normalizeValue(v any) any {
	switch v.(type) {
	case nil, string, bool, int, int32, int64, uint, uint32, uint64, float32, float64, []byte:
		return v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int8, reflect.Int16:
		return rv.Int()
	case reflect.Uint8, reflect.Uint16:
		return int64(rv.Uint())
	case reflect.Slice, reflect.Array:
		list := make([]any, rv.Len())
		for i := range list {
			list[i] = normalizeValue(rv.Index(i).Interface())
		}
		return list
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return v
		}
		m := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			m[iter.Key().String()] = normalizeValue(iter.Value().Interface())
		}
		return m
	}
	return v
}

// payloadToMap converts Qdrant payload map to map[string]any for SearchResult.Metadata.
func payloadToMap(m map[string]*qdrant.Value) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if v != nil {
			out[k] = valueToAny(v)
		}
	}
	return out
}

func valueToAny(v *qdrant.Value) any {
	if v == nil {
		return nil
	}
	switch v.GetKind().(type) {
	case *qdrant.Value_StringValue:
		return v.GetStringValue()
	case *qdrant.Value_IntegerValue:
		return v.GetIntegerValue()
	case *qdrant.Value_DoubleValue:
		return v.GetDoubleValue()
	case *qdrant.Value_BoolValue:
		return v.GetBoolValue()
	case *qdrant.Value_NullValue:
		return nil
	case *qdrant.Value_ListValue:
		lv := v.GetListValue()
		if lv == nil {
			return nil
		}
		vals := lv.GetValues()
		arr := make([]any, len(vals))
		for i, u := range vals {
			arr[i] = valueToAny(u)
		}
		return arr
	case *qdrant.Value_StructValue:
		st := v.GetStructValue()
		if st == nil {
			return nil
		}
		return payloadToMap(st.GetFields())
	default:
		return nil
	}
}

// pointIDNamespace scopes the UUIDv5 point IDs derived from string IDs.
var pointIDNamespace = uuid.MustParse("6f1c2a4e-9d3b-5e7f-8a1c-2b4d6e8f0a13")

// stringIDToPointID maps a string ID to a Qdrant point ID. Qdrant only accepts
// unsigned integers and UUIDs, so the whole string is hashed into a UUIDv5:
// distinct IDs get distinct points, and the same ID always the same point.
// The original string is kept in the payload under idPayloadKey.
func stringIDToPointID(id string) *qdrant.PointId {
	return qdrant.NewID(uuid.NewSHA1(pointIDNamespace, []byte(id)).String())
}

func pointIDToString(id *qdrant.PointId) string {
	if id == nil {
		return ""
	}
	if u := id.GetUuid(); u != "" {
		return u
	}
	return strconv.FormatUint(id.GetNum(), 10)
}
