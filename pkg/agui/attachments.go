package agui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"

	"github.com/hastekit/agent-sdk-go/pkg/agents/attachments"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// ContentPart is the AG-UI user message text/image/document content shape.
// Media sources carry attachment:// file references (or legacy /attachments/ URLs), never inline data.
type ContentPart struct {
	Type     string         `json:"type"`
	Text     string         `json:"text,omitempty"`
	Source   *ContentSource `json:"source,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}
type ContentSource struct {
	Type     string `json:"type"`
	Value    string `json:"value"`
	MimeType string `json:"mimeType,omitempty"`
}

// Keep the existing Go string API while accepting the protocol's content union.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	if m.ContentParts == nil {
		return json.Marshal(plain(m))
	}
	return json.Marshal(struct {
		plain
		Content []ContentPart `json:"content"`
	}{plain(m), m.ContentParts})
}
func (m *Message) UnmarshalJSON(b []byte) error {
	type plain Message
	var wire struct {
		*plain
		Content json.RawMessage `json:"content"`
	}
	*m = Message{}
	wire.plain = (*plain)(m)
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	if len(wire.Content) == 0 || string(wire.Content) == "null" {
		return nil
	}
	if wire.Content[0] == '"' {
		return json.Unmarshal(wire.Content, &m.Content)
	}
	if err := json.Unmarshal(wire.Content, &m.ContentParts); err != nil {
		return err
	}
	for _, p := range m.ContentParts {
		if p.Type == "text" {
			m.Content += p.Text
		}
	}
	return nil
}

// attachmentSourceRef accepts the canonical uploaded file ID and older clients'
// download URLs. Both resolve to the same application-owned immutable file.
func attachmentSourceRef(value string) (attachments.Ref, error) {
	if attachments.IsFileID(value) {
		return attachments.RefFromFileID(value)
	}
	return attachments.RefFromURL(value)
}

func validateMessageAttachments(ctx context.Context, who agents.Principal, sessionID string, msgs []Message, store attachments.Store) error {
	for _, m := range msgs {
		if m.ContentParts != nil && m.Role != RoleUser {
			return fmt.Errorf("multipart content requires user role")
		}
		for i := range m.ContentParts {
			p := &m.ContentParts[i]
			if p.Type == "text" {
				if p.Source != nil {
					return attachments.ErrInvalid
				}
				continue
			}
			if (p.Type != "image" && p.Type != "document") || p.Source == nil || p.Source.Type != "url" {
				return attachments.ErrInvalid
			}
			if store == nil {
				return attachments.ErrUnresolved
			}
			ref, err := attachmentSourceRef(p.Source.Value)
			if err != nil {
				return err
			}
			d, err := store.Lookup(ctx, who, sessionID, ref)
			if err != nil {
				return err
			}
			if p.Type == "image" && !strings.HasPrefix(d.MediaType, "image/") {
				return attachments.ErrInvalid
			}
			// Pin the authorized immutable version; never trust client MIME/metadata.
			ref.Version = d.Version
			p.Source = &ContentSource{Type: "url", Value: attachments.FileID(ref), MimeType: d.MediaType}
			p.Metadata = map[string]any{"filename": d.Filename}
		}
	}
	return nil
}

func messageContent(m Message) responses.InputContent {
	if m.ContentParts == nil {
		return responses.InputContent{{OfInputText: &responses.InputTextContent{Text: m.Content}}}
	}
	out := responses.InputContent{}
	for _, p := range m.ContentParts {
		switch p.Type {
		case "text":
			out = append(out, responses.InputContentUnion{OfInputText: &responses.InputTextContent{Text: p.Text}})
		case "image", "document":
			if p.Source == nil {
				continue
			}
			ref, err := attachmentSourceRef(p.Source.Value)
			if err != nil {
				continue
			}
			fileID := attachments.FileID(ref)
			if p.Type == "image" {
				out = append(out, responses.InputContentUnion{OfInputImage: &responses.InputImageContent{FileID: &fileID, Detail: "auto"}})
			} else {
				name, _ := p.Metadata["filename"].(string)
				out = append(out, responses.InputContentUnion{OfInputFile: &responses.InputFileContent{FileID: &fileID, FileName: &name}})
			}
		}
	}
	return out
}

func historyContentParts(content responses.InputContent) []ContentPart {
	var parts []ContentPart
	hasFile := false
	for _, c := range content {
		if c.OfInputText != nil {
			if t := stripContextBlocks(c.OfInputText.Text); t != "" {
				parts = append(parts, ContentPart{Type: "text", Text: t})
			}
		}
		var fileID *string
		kind, name := "image", "Image"
		if c.OfInputImage != nil {
			fileID = c.OfInputImage.FileID
		}
		if c.OfInputFile != nil {
			fileID = c.OfInputFile.FileID
			kind, name = "document", "Document"
			if c.OfInputFile.FileName != nil {
				name = *c.OfInputFile.FileName
			}
		}
		if fileID != nil && attachments.IsFileID(*fileID) {
			ref, err := attachments.RefFromFileID(*fileID)
			if err != nil {
				continue
			}
			hasFile = true
			parts = append(parts, ContentPart{Type: kind, Source: &ContentSource{Type: "url", Value: attachments.URL(ref)}, Metadata: map[string]any{"filename": name}})
		}
	}
	if !hasFile {
		return nil
	}
	return parts
}

// hasAttachments reports whether any message carries a part other than text:
// the only turns whose validation needs the thread's session.
func hasAttachments(msgs []Message) bool {
	for _, m := range msgs {
		for _, p := range m.ContentParts {
			if p.Type != "text" {
				return true
			}
		}
	}
	return false
}

// New AG-UI conversations use their initial thread ID as the session ID, allowing
// uploads before the first run. Existing threads (including forks) use history.
//
// Only a turn with attachments asks: the run settles its own session from the
// history it loads anyway (see agents.Agent.ExecuteLocal), so a text turn passes
// the thread ID as the new-thread default and reads nothing here.
func attachmentSessionID(ctx context.Context, agent *agents.Agent, who agents.Principal, threadID string) (string, error) {
	manager := agent.History()
	if manager == nil || manager.ConversationPersistenceAdapter == nil {
		return threadID, nil
	}
	// The latest turn carries the thread's conversation. Adapters with native
	// paging read just that row.
	page, err := history.LoadTranscriptPage(ctx, manager.ConversationPersistenceAdapter, who, threadID, history.TranscriptPageOptions{Limit: 1})
	if err != nil {
		return "", err
	}
	if page.Latest != nil && page.Latest.ConversationID != "" {
		return page.Latest.ConversationID, nil
	}
	if n := len(page.Rows); n > 0 && page.Rows[n-1].ConversationID != "" {
		return page.Rows[n-1].ConversationID, nil
	}
	if page.Latest == nil && len(page.Rows) == 0 {
		return threadID, nil // a new thread
	}
	// A latest row stored without one (older history): look further back.
	rows, err := manager.ConversationPersistenceAdapter.LoadMessages(ctx, who, threadID, "")
	if err != nil {
		return "", err
	}
	return sessionIDFromRows(threadID, rows), nil
}

func sessionIDFromRows(fallback string, rows []history.ConversationMessage) string {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].ConversationID != "" {
			return rows[i].ConversationID
		}
	}
	return fallback
}
