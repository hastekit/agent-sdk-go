package history

import (
	"context"
	"log/slog"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"go.opentelemetry.io/otel"
)

var (
	tracer = otel.Tracer("History")
)

// ConversationMessage represents a turn within a thread.
//
// ParentThreadID is the thread that started the conversation: empty for
// user-started conversations, the spawning thread for agent-started ones.
// Hidden marks internal conversations that listing UIs may skip.
type ConversationMessage struct {
	GroupID        string         `json:"group_id,omitempty" db:"group_id"`
	ParentThreadID string         `json:"parent_thread_id,omitempty" db:"parent_thread_id"`
	Hidden         bool           `json:"hidden,omitempty" db:"hidden"`
	RunID          string         `json:"run_id" db:"run_id"`
	ThreadID       string         `json:"thread_id" db:"thread_id"`
	ConversationID string         `json:"conversation_id" db:"conversation_id"`
	Messages       []Message      `json:"messages" db:"messages"`
	Meta           map[string]any `json:"meta" db:"meta"`
}

// Message re-exported from the messages package so callers can keep referring to history.Message
type Message = messages.Message

// Summary represents a conversation summary stored in the summaries table
type Summary struct {
	ID                  string         `json:"id" db:"id"`
	ThreadID            string         `json:"thread_id" db:"thread_id"`
	SummaryMessage      Message        `json:"summary_message" db:"summary_message"`
	LastSummarizedRunID string         `json:"last_summarized_run_id" db:"last_summarized_run_id"`
	CreatedAt           time.Time      `json:"created_at" db:"created_at"`
	Meta                map[string]any `json:"meta" db:"meta"`
}

type ConversationPersistenceAdapter interface {
	NewConversationID(ctx context.Context) string
	NewRunID(ctx context.Context) string
	Now(ctx context.Context) time.Time
	LoadMessages(ctx context.Context, who principal.Principal, threadID string, previousRunID string) ([]ConversationMessage, error)
	// SaveMessages assigns the group (empty selects DefaultGroupID), parent thread (empty for
	// user-started conversations) and hidden flag to a new conversation. Implementations must
	// preserve all three on continuations, incremental saves, and forks. A new thread joining an
	// existing conversation takes that conversation's group, an agent-started one included: groups
	// gather a routine's conversations, and only the parent thread links a thread to its starter.
	// The loop saves its opening message before generation, then saves later increments under the
	// same run ID. Append the supplied messages and replace non-nil metadata, including on saves
	// with no new messages; preserve the run's conversation, thread, and creation time.
	SaveMessages(ctx context.Context, who principal.Principal, groupID, parentThreadID string, hidden bool, runId, previousRunId, threadID string, conversationId string, messages []Message, meta map[string]any) error
	SaveSummary(ctx context.Context, who principal.Principal, summary Summary) error
}

type CommonConversationManager struct {
	ConversationPersistenceAdapter ConversationPersistenceAdapter
	Summarizer                     HistorySummarizer
	MessageFilter                  MessageFilter

	// MessageAttribution controls whether sender-attributed bundles are
	// rewritten with "(Agent)/(Human) <sender> said:" prefixes before being
	// sent to the provider. It is opt-in — off by default, in which case
	// bundles are flattened into the provider message list as-is.
	MessageAttribution bool

	// SteeringNotices controls whether a message that arrived mid-run is
	// followed by a note saying so. On by default; see WithoutSteeringNotices
	// for when to turn it off.
	SteeringNotices bool

	Options []ConversationManagerOptions
}

func NewConversationManager(p ConversationPersistenceAdapter, opts ...ConversationManagerOptions) *CommonConversationManager {
	cm := &CommonConversationManager{
		ConversationPersistenceAdapter: p,
		SteeringNotices:                true,
	}

	for _, o := range opts {
		o(cm)
	}

	return cm
}

type ConversationManagerOptions func(*CommonConversationManager)

func WithSummarizer(summarizer HistorySummarizer) ConversationManagerOptions {
	return func(cm *CommonConversationManager) {
		cm.Summarizer = summarizer
	}
}

func WithMessageFilter(filter MessageFilter) ConversationManagerOptions {
	return func(cm *CommonConversationManager) {
		cm.MessageFilter = filter
	}
}

// WithMessageAttribution enables multi-participant message attribution, which
// rewrites messages from other senders with "(Agent)/(Human) <sender> said:"
// prefixes before sending them to the provider. Attribution is off by default.
func WithMessageAttribution() ConversationManagerOptions {
	return func(cm *CommonConversationManager) {
		cm.MessageAttribution = true
	}
}

// WithoutSteeringNotices suppresses the note that normally follows a message
// which arrived mid-run, leaving such messages indistinguishable from one that
// opened the turn.
//
// Turn it off only when something upstream already conveys the distinction, or
// when an agent's prompt depends on the exact message sequence. The note costs
// a few dozen tokens per interjection and is otherwise worth keeping: without
// it the model cannot tell a correction shouted mid-task from the instruction
// it is already carrying out.
func WithoutSteeringNotices() ConversationManagerOptions {
	return func(cm *CommonConversationManager) {
		cm.SteeringNotices = false
	}
}

type ConversationRunManager struct {
	ConversationPersistenceAdapter

	groupID        string
	parentThreadID string
	hidden         bool
	who            principal.Principal
	conversationId string
	runId          string
	requestedRunID string
	previousRunId  string
	msgIdToRunId   map[string]string
	threadId       string

	convMessages    []ConversationMessage
	oldMessages     []Message
	newMessages     []Message
	lastMessageMeta map[string]any

	// staleToolOutputs counts tool outputs dropped from the run's input (see
	// AsInput).
	staleToolOutputs int

	// agentName is the agent the run entered at (see WithAgentName).
	agentName string

	// AppState is the application's state for the thread: seeded from what a
	// run's caller sends, written by its tools, and saved with each run.
	AppState map[string]any

	// RunState is used to store the state of the run, such as the current step and the usage of the run
	RunState *agentstate.RunState

	summarizer         HistorySummarizer
	summaries          *SummaryResult
	messageFilter      MessageFilter
	messageAttribution bool

	steeringNotices bool
	// steeredIDs holds the bundles this run drained off the queue — the ones
	// the user sent while the run was already working. It is deliberately not
	// persisted: the note it drives is about *when* a message arrived relative
	// to the run that received it, which stops being useful once that run ends
	// and the message is simply part of the thread's history.
	steeredIDs map[string]struct{}

	// justDrained holds the bundles the most recent GetMessages folded in off
	// the queue, waiting to be read once by the loop. It exists because the
	// moment a queued turn is picked up is the only moment worth announcing:
	// it is queued at an iteration boundary but may sit there through several
	// tool calls, and a client told about it any earlier would place it before
	// work that in fact came first.
	justDrained []Message
}

func NewRun(ctx context.Context, cm *CommonConversationManager, who principal.Principal, threadID string, previousRunID string, options ...RunOption) (*ConversationRunManager, error) {
	cr := &ConversationRunManager{
		ConversationPersistenceAdapter: cm.ConversationPersistenceAdapter,
		summarizer:                     cm.Summarizer,
		messageFilter:                  cm.MessageFilter,
		messageAttribution:             cm.MessageAttribution,
		steeringNotices:                cm.SteeringNotices,
		msgIdToRunId:                   make(map[string]string),
		groupID:                        DefaultGroupID,
		AppState:                       map[string]any{},
	}

	// Load messages
	err := cr.LoadMessages(ctx, who, threadID, previousRunID)
	if err != nil {
		return nil, err
	}

	// Load the run state
	var runID string
	if cr.RunState == nil || cr.RunState.IsComplete() || cr.RunState.IsFailed() {
		// Create a new run id
		runID = cr.ConversationPersistenceAdapter.NewRunID(ctx)

		// Carry the last responding agent forward into the fresh run so a
		// new turn can resume where the previous one left off (sticky
		// handoff). Nothing else reads LastAgentName, so this is inert
		// unless an agent opts into sticky routing.
		//
		// ContextTokens carries forward too: it measures how full the
		// context window already is, which is a property of the thread, not
		// of a single run. Resetting it to zero would make the first
		// GetMessages of every turn see "no context yet" and skip
		// summarization — so an agent that answers in one LLM call per turn
		// (no tool loop) would never summarize at all.
		//
		// Background tasks carry forward for the same reason: a task outlives
		// the run that started it, so the record of what is still outstanding
		// belongs to the thread. Left behind, a task would stop being reported
		// the moment the user took a turn of their own — and the reader has no
		// other way to know it is still working. Each is dropped when its
		// result arrives, which is what keeps the list from growing forever.
		var lastAgent string
		var contextTokens, pendingContextTokens int
		var backgroundTasks map[string]agentstate.BackgroundTask
		var activated []string
		var toolState map[string]string
		// The compaction is the thread's too: without it, the next turn would
		// send the whole of a run that was compacted while it worked.
		var compaction *agentstate.Compaction
		if cr.RunState != nil {
			compaction = cr.RunState.Compaction
			// Deferred tools a search made available stay so for the thread,
			// and so do the records the SDK's tools keep.
			activated = cr.RunState.ActivatedDeferredTools
			toolState = cr.RunState.ToolState
			lastAgent = cr.RunState.LastAgentName
			backgroundTasks = cr.RunState.BackgroundTasks
			contextTokens = cr.RunState.ContextTokens
			// The estimate carries too, though it is usually zero here: a run
			// that ends normally does so straight after an LLM call, and that
			// call's usage report cleared it. The exception is a cancelled run,
			// which appends synthetic tool results and a cancellation notice
			// and then completes without calling the model again — leaving real
			// messages in history that nothing has measured. Carrying a zero
			// costs nothing; dropping a non-zero one would under-count the next
			// turn.
			pendingContextTokens = cr.RunState.PendingContextTokens
		}
		cr.RunState = agentstate.NewRunState(agentstate.WithStartedAt(cr.now(ctx)))
		cr.RunState.LastAgentName = lastAgent
		cr.RunState.ContextTokens = contextTokens
		cr.RunState.PendingContextTokens = pendingContextTokens
		cr.RunState.BackgroundTasks = backgroundTasks
		cr.RunState.Compaction = compaction
		cr.RunState.ActivatedDeferredTools = activated
		cr.RunState.ToolState = toolState
	} else {
		// Continuing the previous run
		runID = cr.previousRunId
	}

	// Store the run id
	cr.runId = runID

	// Apply options after restoring pending state, so a new execution ID can
	// continue an approval without losing the tool state it is resuming.
	for _, o := range options {
		o(cr)
	}
	if cr.requestedRunID != "" {
		cr.runId = cr.requestedRunID
	}

	if cr.conversationId == "" {
		cr.conversationId = cr.ConversationPersistenceAdapter.NewConversationID(ctx)
	}

	return cr, nil
}

type RunOption func(manager *ConversationRunManager)

// WithGroupID assigns a group to a new conversation. Restored threads and forks
// retain their original group. Empty selects DefaultGroupID.
func WithGroupID(id string) RunOption {
	return func(cm *ConversationRunManager) {
		if cm.previousRunId == "" {
			cm.groupID = NormalizeGroupID(id)
		}
	}
}

// WithParentThreadID records the thread that started a new conversation, for
// conversations an agent spawns. Restored threads and forks retain their
// original parent. Empty marks a user-started conversation.
func WithParentThreadID(id string) RunOption {
	return func(cm *ConversationRunManager) {
		if cm.previousRunId == "" {
			cm.parentThreadID = id
		}
	}
}

// WithHidden marks a new conversation as internal, for listing UIs to skip.
// Restored threads and forks retain their original visibility.
func WithHidden(hidden bool) RunOption {
	return func(cm *ConversationRunManager) {
		if cm.previousRunId == "" {
			cm.hidden = hidden
		}
	}
}

// DefaultGroupID is the group used for ordinary conversations.
const DefaultGroupID = "default"

// NormalizeGroupID selects the default group when no ID is supplied.
func NormalizeGroupID(id string) string {
	if id == "" {
		return DefaultGroupID
	}
	return id
}

// WithRunID selects a caller-provided execution ID. It must be new in this
// namespace. Omit it to retain generated IDs and legacy paused-run continuation.
func WithRunID(id string) RunOption {
	return func(cr *ConversationRunManager) { cr.requestedRunID = id }
}

// WithDefaultConversationID selects the conversation ID only for a new conversation.
// Restored threads and forks retain the conversation they already belong to.
func WithDefaultConversationID(id string) RunOption {
	return func(cm *ConversationRunManager) {
		if cm.conversationId == "" {
			cm.conversationId = id
		}
	}
}

func WithConversationID(cid string) RunOption {
	return func(cm *ConversationRunManager) {
		cm.conversationId = cid
	}
}

// AgentMetaKey is the saved row meta entry under which SaveMessages records
// the agent the run entered at (see WithAgentName).
const AgentMetaKey = "agent_name"

// WithAgentName records the agent the run entered at, which SaveMessages
// stores in each saved row's meta under AgentMetaKey. A thread belongs to the
// agent its first run entered at, so agents sharing one store can each list
// only their own threads (see ThreadInfo.AgentName). It is the entry agent,
// not whichever one is answering: a run handed off to a specialist still
// records the agent the user was talking to.
func WithAgentName(name string) RunOption {
	return func(cm *ConversationRunManager) {
		cm.agentName = name
	}
}

// AddMessageOption adjusts how an appended message is accounted for.
type AddMessageOption func(*addMessageConfig)

type addMessageConfig struct {
	estimate bool
	input    bool
}

// AlreadyMeasured marks a bundle whose tokens the most recent usage report
// already covers, so it is appended without being estimated on top.
//
// Exactly one thing qualifies: the model's own reply, appended straight after
// TrackUsage, which counted it as part of that call's reported total. Anything
// else added during a run — tool results, user turns, synthetic messages — has
// not been weighed by any provider yet and must be estimated, so it takes the
// default.
func AlreadyMeasured() AddMessageOption {
	return func(c *addMessageConfig) { c.estimate = false }
}

// AsInput marks a bundle from outside the run — the turn it was started with —
// rather than one of the run's own.
//
// Input is held to one rule the run's own messages are not: a tool output is
// kept only alongside the call it answers, as a full-history client replays
// them. A client's result for a tool the run is waiting on goes to the waiting
// tool through the stream broker, and a paused call is answered by an
// interrupt resolution, so an output arriving on its own answers nothing the
// run can use — a result that arrived after its run moved on, a duplicate, or
// one for a call never made — and a provider would reject it.
func AsInput() AddMessageOption {
	return func(c *addMessageConfig) { c.input = true }
}

// AddMessages appends a bundle to the run
func (cm *ConversationRunManager) AddMessages(ctx context.Context, message Message, opts ...AddMessageOption) {
	cfg := addMessageConfig{estimate: true}
	for _, o := range opts {
		o(&cfg)
	}
	cm.processIncoming(ctx, message, false, cfg)
}

// AddMessagesToQueue appends bundles sent into the run while it was going.
// They are input (see AsInput).
func (cm *ConversationRunManager) AddMessagesToQueue(ctx context.Context, msgs []Message) {
	for _, m := range msgs {
		cm.processIncoming(ctx, m, true, addMessageConfig{estimate: true, input: true})
	}
}

// GetMessages is the conversation to send agentName's model, summarized first
// when the summarizer says so, for who the run acts for.
func (cm *ConversationRunManager) GetMessages(ctx context.Context, agentName string, who principal.Principal, observer SummarizationObserver) ([]responses.InputMessageUnion, error) {
	cm.RunState.LastAgentName = agentName

	if cm.summarizer != nil {
		if err := cm.summarize(ctx, who, observer); err != nil {
			return nil, err
		}
	}

	// Queued messages join this run's messages after summarization, so they
	// are always in the kept tail: the model has not answered them yet. They
	// already carry this run's id from when they were queued — QueuedMessages is
	// not carried into a fresh RunState, so a queued message is only ever
	// drained by the same run that queued it.
	if len(cm.RunState.QueuedMessages) > 0 {
		// Everything on the queue arrived after this run started working —
		// that is what the queue is for. Record the bundles so the outgoing
		// list can say so; they are otherwise indistinguishable from the turn
		// that opened the run.
		for _, m := range cm.RunState.QueuedMessages {
			cm.markSteered(m)
		}
		cm.justDrained = append(cm.justDrained, cm.RunState.QueuedMessages...)
		cm.newMessages = append(cm.newMessages, cm.RunState.QueuedMessages...)
		cm.RunState.QueuedMessages = nil
	}

	msgList := cm.view()

	if cm.messageFilter != nil {
		msgList = cm.messageFilter.Filter(ctx, msgList, agentName)
	}
	return cm.attributeMessages(msgList, agentName), nil
}

// view is the conversation as the model sees it: loaded history and this
// run's messages, with the thread's compaction applied.
func (cm *ConversationRunManager) view() []Message {
	// Its own backing array: appending to oldMessages could write into its
	// spare capacity, and a filter would then mutate stored history.
	msgList := make([]Message, 0, len(cm.oldMessages)+len(cm.newMessages))
	msgList = append(msgList, cm.oldMessages...)
	msgList = append(msgList, cm.newMessages...)
	compacted, ok := applyCompaction(msgList, cm.RunState.Compaction)
	if !ok {
		// Persistence already trimmed past the boundary; its summary row
		// stands in for this one.
		cm.RunState.Compaction = nil
	}
	return compacted
}

// summarize hands the summarizer the conversation the model would be sent —
// loaded history and everything this run has produced so far — and applies
// what it decides to cut. A run's own output is the fastest-growing part of the
// request, so the cut may fall inside the run in flight.
func (cm *ConversationRunManager) summarize(ctx context.Context, who principal.Principal, observer SummarizationObserver) error {
	candidates := cm.view()
	shouldSummarize, err := cm.summarizer.ShouldSummarize(ctx, cm.msgIdToRunId, candidates, cm.contextTokens())
	if err != nil || !shouldSummarize {
		return err
	}
	_, err = cm.runSummarizer(ctx, observer, candidates, func() (*SummaryResult, error) {
		return cm.summarizer.Summarize(ctx, who, cm.msgIdToRunId, candidates, cm.contextTokens())
	})
	return err
}

// Compact cuts the conversation on demand, keeping keepFraction of the recent
// tail the summarizer usually keeps. The loop calls it after the provider
// refused a request as too long. It reports whether anything was cut.
func (cm *ConversationRunManager) Compact(ctx context.Context, who principal.Principal, observer SummarizationObserver, keepFraction float64) (bool, error) {
	forced, ok := cm.summarizer.(ForcedSummarizer)
	if !ok {
		return false, nil
	}
	candidates := cm.view()
	return cm.runSummarizer(ctx, observer, candidates, func() (*SummaryResult, error) {
		return forced.SummarizeForced(ctx, who, cm.msgIdToRunId, candidates, keepFraction)
	})
}

// runSummarizer runs one summarization and applies its result.
func (cm *ConversationRunManager) runSummarizer(ctx context.Context, observer SummarizationObserver, candidates []Message, summarize func() (*SummaryResult, error)) (compacted bool, err error) {
	var result *SummaryResult
	if observer != nil {
		observer(true, nil, nil)
	}
	defer func() {
		if observer != nil {
			if !compacted {
				result = nil
			}
			observer(false, result, err)
		}
	}()

	result, err = summarize()
	if err != nil || result == nil {
		return false, err
	}

	// Bill what the summary cost. Its request size says nothing about the
	// agent's context window, so ContextTokens is left to the step below.
	cm.TrackAuxiliaryUsage(result.Usage)
	return cm.applySummary(ctx, candidates, result), nil
}

// applySummary records the cut a summarizer made as the thread's compaction.
// It reports false when the result cuts nothing.
func (cm *ConversationRunManager) applySummary(ctx context.Context, candidates []Message, result *SummaryResult) bool {
	cut := len(candidates) - len(result.MessagesToKeep)
	if cut < 0 || !keptIsSuffix(candidates, result.MessagesToKeep) {
		slog.WarnContext(ctx, "summarizer kept messages that are not the conversation's tail; ignoring it")
		return false
	}
	if cut == 0 {
		return false
	}
	if cut == len(candidates) {
		// The newest turn is what the model has to answer; never send nothing.
		slog.WarnContext(ctx, "summarizer cut the whole conversation; ignoring it")
		return false
	}
	through := candidates[cut-1]
	if through.ID == "" {
		slog.WarnContext(ctx, "summarizer cut after a message with no id; ignoring it")
		return false
	}
	if cm.RunState.Compaction != nil && cm.RunState.Compaction.Summary != nil && through.ID == cm.RunState.Compaction.Summary.ID {
		// Only the previous summary was cut: nothing new.
		return false
	}

	// A summary is persisted as "history up to and including run X is
	// covered". Naming the run still being written would drop it on reload.
	if result.LastSummarizedRunID == cm.runId {
		slog.WarnContext(ctx, "summarizer covered the in-flight run; not persisting the summary boundary",
			"run_id", cm.runId)
		result.LastSummarizedRunID = ""
	}

	cm.RunState.Compaction = &agentstate.Compaction{ThroughMessageID: through.ID, Summary: result.Summary}
	if result.Summary != nil && result.Summary.ID != "" {
		// The summary stands where the message it ends at stood.
		cm.msgIdToRunId[result.Summary.ID] = cm.msgIdToRunId[through.ID]
	}
	if result.LastSummarizedRunID != "" {
		cm.summaries = result
	}

	// The last measurement described the uncompacted prompt. Until the next
	// call measures again, estimate what is left.
	pending := 0
	for _, m := range candidates[cut:] {
		pending += estimateBundleTokens(m)
	}
	if result.Summary != nil {
		pending += estimateBundleTokens(*result.Summary)
	}
	cm.RunState.ContextTokens = 0
	cm.RunState.PendingContextTokens = pending
	return true
}

// keptIsSuffix reports whether kept is the tail of msgs, by id.
func keptIsSuffix(msgs, kept []Message) bool {
	off := len(msgs) - len(kept)
	if off < 0 {
		return false
	}
	for i, m := range kept {
		if msgs[off+i].ID != m.ID {
			return false
		}
	}
	return true
}

// markSteered records that a bundle reached this run mid-flight rather than
// opening it.
// TakeSteeredMessages returns the bundles the last GetMessages folded in from
// the queue, and forgets them — so a caller that reports them reports each
// exactly once.
//
// Nil on every call but the one right after a drain, which is the point: it
// answers "did anything arrive mid-run, and has the run now picked it up?"
func (cm *ConversationRunManager) TakeSteeredMessages() []Message {
	drained := cm.justDrained
	cm.justDrained = nil
	return drained
}

func (cm *ConversationRunManager) markSteered(m Message) {
	if m.ID == "" || !cm.steeringNotices {
		return
	}
	if cm.steeredIDs == nil {
		cm.steeredIDs = map[string]struct{}{}
	}
	cm.steeredIDs[m.ID] = struct{}{}
}

// trackRun records which run a bundle belongs to. LoadMessages does this for
// persisted history; without the same for messages produced during the run,
// every in-flight bundle looks up to the empty run id and the summarizer groups
// them into one nameless pseudo-run — pooled with the re-injected summary, whose
// id is also empty.
func (cm *ConversationRunManager) trackRun(m Message) {
	if m.ID == "" {
		return
	}
	if cm.msgIdToRunId == nil {
		cm.msgIdToRunId = map[string]string{}
	}
	cm.msgIdToRunId[m.ID] = cm.runId
}

func (cm *ConversationRunManager) LoadMessages(ctx context.Context, who principal.Principal, threadID string, previousRunID string) error {
	cm.threadId = threadID

	if cm.ConversationPersistenceAdapter == nil {
		return nil
	}

	// Don't have to reload
	if len(cm.oldMessages) > 0 {
		return nil
	}

	convMessages, err := cm.ConversationPersistenceAdapter.LoadMessages(ctx, who, threadID, previousRunID)
	if err != nil {
		return err
	}

	oldMessages := []Message{}
	for _, msg := range convMessages {
		for _, bundle := range msg.Messages {
			cm.msgIdToRunId[bundle.ID] = msg.RunID
		}
		cm.threadId = msg.ThreadID
		cm.conversationId = msg.ConversationID
		cm.groupID = NormalizeGroupID(msg.GroupID)
		cm.parentThreadID = msg.ParentThreadID
		cm.hidden = msg.Hidden
		cm.previousRunId = msg.RunID

		oldMessages = append(oldMessages, msg.Messages...)

		// Store the most recent message's meta for run state loading
		// The last message in the chain contains the current run state
		if msg.Meta != nil {
			cm.lastMessageMeta = msg.Meta
		}
	}

	// Initialize lastMessageMeta if no messages were found
	if cm.lastMessageMeta == nil {
		cm.lastMessageMeta = make(map[string]any)
	}

	cm.who = who
	cm.convMessages = convMessages
	cm.oldMessages = oldMessages
	cm.RunState = agentstate.LoadRunStateFromMeta(cm.lastMessageMeta)
	cm.loadSubAgentContext(ctx)

	return nil
}

// GetMeta returns the meta from the most recent message
func (cm *ConversationRunManager) GetMeta() map[string]any {
	return cm.lastMessageMeta
}

// GetGroupID returns the group of the new or restored conversation.
func (cm *ConversationRunManager) GetGroupID() string {
	return cm.groupID
}

// GetParentThreadID returns the thread that started the new or restored
// conversation, or empty for a user-started one.
func (cm *ConversationRunManager) GetParentThreadID() string {
	return cm.parentThreadID
}

// GetRunID returns the current run ID.
func (cm *ConversationRunManager) GetRunID() string {
	return cm.runId
}

// GetConversationID GetOrCreateConversationID returns the conversation ID, if it doesn't exist it will create one
func (cm *ConversationRunManager) GetConversationID() string {
	return cm.conversationId
}

func (cm *ConversationRunManager) SaveMessages(ctx context.Context) error {
	savedAt := cm.now(ctx)
	var metaOptions []agentstate.MetaOption
	if cm.RunState.IsComplete() || cm.RunState.IsPaused() || cm.RunState.IsFailed() {
		metaOptions = append(metaOptions, agentstate.WithCompletedAt(savedAt))
	}
	meta := cm.RunState.ToMeta(metaOptions...)
	if meta == nil {
		meta = map[string]any{}
	}

	meta["app_state"] = cm.AppState

	if cm.agentName != "" {
		meta[AgentMetaKey] = cm.agentName
	}

	if cm.summaries != nil {
		sum := Summary{
			ID:                  cm.summaries.SummaryID,
			ThreadID:            cm.threadId,
			LastSummarizedRunID: cm.summaries.LastSummarizedRunID,
			CreatedAt:           savedAt,
			Meta: map[string]any{
				"is_summary": true,
			},
		}

		if cm.summaries.Summary != nil {
			sum.SummaryMessage = *cm.summaries.Summary
		}

		if cm.ConversationPersistenceAdapter != nil {
			err := cm.ConversationPersistenceAdapter.SaveSummary(ctx, cm.who, sum)
			if err != nil {
				return err
			}
		}

		cm.summaries = nil
	}

	if cm.ConversationPersistenceAdapter != nil {
		err := cm.ConversationPersistenceAdapter.SaveMessages(ctx, cm.who, cm.groupID, cm.parentThreadID, cm.hidden, cm.runId, cm.previousRunId, cm.threadId, cm.conversationId, cm.newMessages, meta)
		if err != nil {
			return err
		}
	}

	runState := agentstate.LoadRunStateFromMeta(meta)
	if runState.IsComplete() {
		cm.previousRunId = cm.runId
		cm.runId = cm.nextRunID(ctx)
	}

	cm.lastMessageMeta = meta
	cm.oldMessages = append(cm.oldMessages, cm.newMessages...)
	cm.newMessages = nil

	return nil
}

// TrackUsage records a call made *as* the agent — one whose input was the
// conversation itself. It bills the tokens and refreshes the measured half of
// the context-occupancy signal.
//
// TotalTokens, because the signal predicts the size of the *next* prompt, and
// both halves of the total are in it: the prompt just sent, plus the reply,
// which is appended to history a moment later. Both are numbers the provider
// gave us, so neither belongs in the estimate — and the reply least of all,
// since a reasoning-heavy one is mostly opaque thinking blocks the estimator
// cannot see inside and would score near zero.
func (cm *ConversationRunManager) TrackUsage(usage *responses.Usage) {
	if usage == nil {
		return
	}
	cm.accumulateUsage(usage)

	// Everything up to and including the reply is now measured, so the running
	// estimate that stood in for it has served its purpose. The reply is
	// appended with AlreadyMeasured so it is not counted a second time.
	cm.RunState.ContextTokens = usage.TotalTokens
	cm.RunState.PendingContextTokens = 0
}

// contextTokens is what the summarizer triggers on: the last measured prompt
// plus an estimate of everything appended since. Neither half is sufficient
// alone — the measurement is always at least one call stale, and the estimate
// only covers the delta.
func (cm *ConversationRunManager) contextTokens() int {
	return cm.RunState.ContextTokens + cm.RunState.PendingContextTokens
}

// ContextTokens reports how full the context window is by that same reckoning,
// for callers outside this package — a pre-call budget check, say, which wants
// the estimate the next prompt will be built from.
func (cm *ConversationRunManager) ContextTokens() int {
	return cm.contextTokens()
}

// TrackAuxiliaryUsage bills a call made *on behalf of* the run against some
// other prompt — summarization being the one that exists today. Those tokens
// are real spend and belong in the run's total, but their size says nothing
// about how full the agent's context window is: a summarization request is its
// own instruction plus a flattened transcript, with none of the agent's tools or
// system prompt. Folding it into ContextTokens would hand the summarizer a
// reading of a conversation that is not the one it is deciding about.
func (cm *ConversationRunManager) TrackAuxiliaryUsage(usage *responses.Usage) {
	if usage == nil {
		return
	}
	cm.accumulateUsage(usage)
}

func (cm *ConversationRunManager) accumulateUsage(usage *responses.Usage) {
	cm.RunState.Usage.InputTokens += usage.InputTokens
	cm.RunState.Usage.OutputTokens += usage.OutputTokens
	cm.RunState.Usage.InputTokensDetails.CachedTokens += usage.InputTokensDetails.CachedTokens
	cm.RunState.Usage.InputTokensDetails.CacheWriteTokens += usage.InputTokensDetails.CacheWriteTokens
	total, add := &cm.RunState.Usage.InputTokensDetails.CacheWriteTokensDetails, usage.InputTokensDetails.CacheWriteTokensDetails
	total.TTL5mTokens += add.TTL5mTokens
	total.TTL30mTokens += add.TTL30mTokens
	total.TTL1hTokens += add.TTL1hTokens
	total.TTL12hTokens += add.TTL12hTokens
	cm.RunState.Usage.OutputTokensDetails.ReasoningTokens += usage.OutputTokensDetails.ReasoningTokens
	cm.RunState.Usage.TotalTokens += usage.TotalTokens
}

func (cm *ConversationRunManager) loadSubAgentContext(ctx context.Context) {
	data := cm.lastMessageMeta["app_state"]

	if data == nil {
		return
	}

	buf, err := sonic.Marshal(data)
	if err != nil {
		slog.ErrorContext(ctx, "failed to marshal state", "error", err)
		return
	}

	if err = sonic.Unmarshal(buf, &cm.AppState); err != nil {
		slog.ErrorContext(ctx, "failed to unmarshal state", "error", err)
		return
	}
}

// ProcessIncomingMessages appends an inbound message, estimating its size
// against the context window. It is input (see AsInput). Use AddMessages
// with AlreadyMeasured to append one the provider has already counted.
func (cm *ConversationRunManager) ProcessIncomingMessages(ctx context.Context, message Message, queue bool) {
	cm.processIncoming(ctx, message, queue, addMessageConfig{estimate: true, input: true})
}

func (cm *ConversationRunManager) processIncoming(ctx context.Context, message Message, queue bool, cfg addMessageConfig) {
	// A background task's result landing is the answer to something the run is
	// carrying, the same as an approval is — so it is reconciled here, where
	// every incoming bundle already passes and where the run state is to hand.
	// Both ways a result can arrive reach this: the turn that opens a run
	// woken by one, and the queue a run already going drains.
	if len(message.ToolStateUpdates) > 0 {
		// A result's records are its task's to make, and only once: a bundle
		// that claims a task the thread is not waiting on changes nothing.
		if cm.RunState != nil {
			if _, waiting := cm.RunState.BackgroundTasks[message.BackgroundTaskID]; waiting {
				cm.RunState.ApplyToolState(message.ToolStateUpdates)
			}
		}
		message.ToolStateUpdates = nil
	}
	cm.RunState.CompleteBackgroundTask(message.BackgroundTaskID)

	// Process incoming message, and extract tool approvals and user messages
	hasNewApproval := false
	var stored []responses.InputMessageUnion
	calls := map[string]bool{}
	for _, msg := range message.Messages {
		if msg.OfFunctionCallInterruptResolution != nil {
			// Interrupt resume path. approve/reject actions drain onto the
			// QueuedApprovals/QueuedRejections queues. A data-carrying
			// resolution (Content set, e.g. a submitted form) is also kept
			// on RunState.Resolutions so the resuming tool receives the full
			// resolution — Content included — through its ResumeMessages.
			r := msg.OfFunctionCallInterruptResolution
			for _, res := range r.Resolutions {
				switch res.Action {
				case responses.InterruptActionApprove:
					hasNewApproval = true
					cm.RunState.QueuedApprovals = append(cm.RunState.QueuedApprovals, res.CallID)
					if len(res.Content) > 0 {
						if cm.RunState.Resolutions == nil {
							cm.RunState.Resolutions = map[string]responses.InterruptResolution{}
						}
						cm.RunState.Resolutions[res.CallID] = res
					}
				case responses.InterruptActionReject:
					hasNewApproval = true
					cm.RunState.QueuedRejections = append(cm.RunState.QueuedRejections, res.CallID)
				}
			}
		} else if out := msg.OfFunctionCallOutput; cfg.input && out != nil && !calls[out.CallID] {
			slog.Warn("dropping a tool output with no call alongside it", slog.String("call_id", out.CallID))
			cm.staleToolOutputs++
		} else {
			if call := msg.OfFunctionCall; call != nil {
				calls[call.CallID] = true
			}
			stored = append(stored, msg)
		}
	}

	if len(stored) > 0 {
		// Persist only the real messages. Interrupt resolutions were drained
		// into the queues above and must never reach history or the LLM
		// provider — their type isn't a valid provider input item, so a
		// replayed bundle that still carried one would be rejected. When the
		// bundle came mixed (resolution prepended to a turn's messages, as
		// the AG-UI handler does), drop the resolution; otherwise keep the
		// original bundle as-is.
		bundle := message
		if len(stored) != len(message.Messages) {
			bundle.Messages = stored
		}
		// Stamped here, where it joins the run, and only when it is kept: an
		// approval-only bundle never reads the clock.
		if bundle.CreatedAt.IsZero() {
			bundle.CreatedAt = cm.now(ctx)
		}
		cm.trackRun(bundle)

		// Unless a usage report already covers this message, it reaches the
		// provider unweighed on the next call. Estimate it so the summarizer is
		// not deciding against a reading that predates it. Queued messages count
		// from the moment they are queued: draining only moves them between
		// slices.
		if cfg.estimate {
			cm.RunState.PendingContextTokens += estimateBundleTokens(bundle)
		}

		if queue {
			cm.RunState.QueuedMessages = append(cm.RunState.QueuedMessages, bundle)
		} else {
			cm.newMessages = append(cm.newMessages, bundle)
		}
	}

	// If we are waiting for approval, and got an new approval message, move to execute tools
	//  - If new approval is not received, let the user messages be in the queue
	if cm.RunState.CurrentStep == agentstate.StepAwaitApproval {
		if hasNewApproval {
			cm.RunState.CurrentStep = agentstate.StepExecuteTools
		}
	}
}

// OnlyStaleToolOutputs reports whether everything the run was given so far was
// tool outputs it dropped (see AsInput): there is nothing new for the model
// to answer.
func (cm *ConversationRunManager) OnlyStaleToolOutputs() bool {
	return cm.staleToolOutputs > 0 && len(cm.newMessages) == 0 && cm.RunState.CurrentStep == agentstate.StepCallLLM
}

// ProcessInterrupts records the bookkeeping for a paused tool call across
// every interrupt mode (human approval, URL elicitation, …). It tracks the
// nested parent↔child relationship — so agent→tool→agent→tool resume works
// for all modes — and stashes the Interrupt record (mode + payload) in
// RunState.Interrupts so the pause chunk can surface mode-specific data to
// the UI.
func (cm *ConversationRunManager) ProcessInterrupts(parentToolCall responses.FunctionCallMessage, interrupts []responses.Interrupt) {
	if cm.RunState.PendingNestedToolCalls == nil {
		cm.RunState.PendingNestedToolCalls = map[string]string{}
	}
	if cm.RunState.PausedToolCalls == nil {
		cm.RunState.PausedToolCalls = map[string]responses.FunctionCallMessage{}
	}
	if cm.RunState.Interrupts == nil {
		cm.RunState.Interrupts = map[string]responses.Interrupt{}
	}

	for _, intr := range interrupts {
		// This is the tool that has raised the interrupt
		call := intr.FunctionCallMessage

		cm.RunState.ToolsAwaitingApproval = append(cm.RunState.ToolsAwaitingApproval, call)

		// Track the parent so resume can flatten the nested call.
		cm.RunState.PendingNestedToolCalls[call.CallID] = parentToolCall.CallID

		// Nested only when the interrupt bubbled up from a different
		// (inner) call than the parent the loop is pausing on. A top-level
		// tool raising its own interrupt has parent == call.
		intr.IsNested = call.CallID != parentToolCall.CallID
		cm.RunState.Interrupts[call.CallID] = intr
	}

	// Add the parent tool call to the paused tool calls so the loop
	// re-executes it (with ShouldResume) once the user resolves.
	cm.RunState.PausedToolCalls[parentToolCall.CallID] = parentToolCall
}

// now reads the run's clock from the persistence adapter, which a durable
// runtime wraps with a reading its replay repeats. A manager built without an
// adapter has nothing to ask.
func (cm *ConversationRunManager) now(ctx context.Context) time.Time {
	if cm.ConversationPersistenceAdapter == nil {
		return time.Now().UTC()
	}
	return cm.ConversationPersistenceAdapter.Now(ctx).UTC()
}

// nextRunID mints the id the thread's next run will be saved under, from the
// persistence adapter — the same source the run's first id came from, and one
// a durable runtime records rather than redrawing on each replay.
func (cm *ConversationRunManager) nextRunID(ctx context.Context) string {
	if cm.ConversationPersistenceAdapter == nil {
		return uuid.NewString()
	}
	return cm.ConversationPersistenceAdapter.NewRunID(ctx)
}

// Close releases the persistence adapter if it owns resources. Call only after
// all users of this manager have stopped. Shared adapters must have one owner.
func (cm *CommonConversationManager) Close() error {
	if closer, ok := cm.ConversationPersistenceAdapter.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}
