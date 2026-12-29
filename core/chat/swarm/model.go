// Package swarm provides read-only discovery, parsing, graph projection, and
// watching for local Antigravity CLI (/swarm) session artifacts.
package swarm

type Status string

const (
	StatusLive Status = "live"
	StatusIdle Status = "idle"
	StatusDone Status = "done"
)

type MemberGroup string

const (
	GroupCoordinator MemberGroup = "coordinator"
	GroupActive      MemberGroup = "active"
	GroupStandingBy  MemberGroup = "standing_by"
	GroupRetired     MemberGroup = "retired"
)

type Goal struct {
	Title string `json:"title,omitempty"`
	Line  string `json:"line,omitempty"`
}

type TaskItem struct {
	Member        string `json:"member"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	InReview      bool   `json:"in_review,omitempty"`
	CurrentAction string `json:"current_action,omitempty"`
	Model         string `json:"model,omitempty"`
}

type Thread struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Goal      string     `json:"goal,omitempty"`
	Status    string     `json:"status"`
	Done      int        `json:"done"`
	Total     int        `json:"total"`
	NowAction string     `json:"now_action,omitempty"`
	Tasks     []TaskItem `json:"tasks,omitempty"`
	IsOther   bool       `json:"is_other,omitempty"`
}

type Member struct {
	Name            string      `json:"name"`
	ConversationID  string      `json:"conversation_id,omitempty"`
	Role            string      `json:"role,omitempty"`
	Group           MemberGroup `json:"group"`
	Internal        bool        `json:"internal,omitempty"`
	Phase           string      `json:"phase,omitempty"`
	WakeMode        string      `json:"wake_mode,omitempty"`
	Killed          bool        `json:"killed,omitempty"`
	Model           string      `json:"model,omitempty"`
	WorkspaceMode   string      `json:"workspace_mode,omitempty"`
	WorkspacePath   string      `json:"workspace_path,omitempty"`
	TaskTitle       string      `json:"task_title,omitempty"`
	CurrentAction   string      `json:"current_action,omitempty"`
	InReview        bool        `json:"in_review,omitempty"`
	LastPostSeq     int         `json:"last_post_seq,omitempty"`
	LastPostPreview string      `json:"last_post_preview,omitempty"`
	LastReadSeq     int         `json:"last_read_seq,omitempty"`
	WaitSince       int         `json:"wait_since,omitempty"`
	SpawnStepIndex  int         `json:"spawn_step_index,omitempty"`
}

type Post struct {
	Seq           int      `json:"seq"`
	Agent         string   `json:"agent"`
	Recipients    []string `json:"recipients,omitempty"`
	Text          string   `json:"text"`
	Time          string   `json:"time,omitempty"`
	UnixSec       int64    `json:"unix_sec,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	RequestID     string   `json:"request_id,omitempty"`
	HasAllMention bool     `json:"has_all_mention,omitempty"`
	HasNoMention  bool     `json:"has_no_mention,omitempty"`
}

type Snapshot struct {
	HasSwarm        bool     `json:"has_swarm"`
	Revision        uint64   `json:"revision"`
	Version         int      `json:"version,omitempty"`
	SwarmID         string   `json:"swarm_id,omitempty"`
	Title           string   `json:"title,omitempty"`
	Status          Status   `json:"status,omitempty"`
	CreatedAt       string   `json:"created_at,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	HasPlan         bool     `json:"has_plan,omitempty"`
	Goal            Goal     `json:"goal,omitempty"`
	TasksDone       int      `json:"tasks_done"`
	TasksTotal      int      `json:"tasks_total"`
	InReviewCount   int      `json:"in_review_count"`
	OpenThreads     int      `json:"open_threads"`
	ActiveCount     int      `json:"active_count"`
	StandingByCount int      `json:"standing_by_count"`
	RetiredCount    int      `json:"retired_count"`
	Threads         []Thread `json:"threads,omitempty"`
	Members         []Member `json:"members,omitempty"`
	Posts           []Post   `json:"posts,omitempty"`
	TotalPosts      int      `json:"total_posts"`
	DurationSec     int64    `json:"duration_sec"`
	AllMentionPosts int      `json:"all_mention_posts"`
	SchemaWarning   string   `json:"schema_warning,omitempty"`
}

type GraphOptions struct {
	MaxSeq       int  `json:"max_seq,omitempty"`
	HideInactive bool `json:"hide_inactive,omitempty"`
	ExpandAll    bool `json:"expand_all,omitempty"`
}

type HiveMemberDot struct {
	Name    string      `json:"name"`
	Group   MemberGroup `json:"group"`
	JustAct bool        `json:"just_act,omitempty"`
}

type HiveCell struct {
	ID            string          `json:"id"`
	Title         string          `json:"title"`
	IsCoordinator bool            `json:"is_coordinator,omitempty"`
	IsOther       bool            `json:"is_other,omitempty"`
	Done          int             `json:"done"`
	Total         int             `json:"total"`
	Progress      float32         `json:"progress"`
	JustSent      bool            `json:"just_sent,omitempty"`
	Members       []HiveMemberDot `json:"members,omitempty"`
	OverflowCount int             `json:"overflow_count,omitempty"`
}

type HiveMessageEdge struct {
	FromCellID string `json:"from_cell_id"`
	ToCellID   string `json:"to_cell_id"`
	FromMember string `json:"from_member"`
	ToMember   string `json:"to_member"`
}

type HiveWaitEdge struct {
	FromCellID string `json:"from_cell_id"`
	ToCellID   string `json:"to_cell_id"`
	FromMember string `json:"from_member"`
	ToMember   string `json:"to_member"`
}

type HiveGraph struct {
	Seq          int               `json:"seq"`
	TotalSeq     int               `json:"total_seq"`
	Cells        []HiveCell        `json:"cells"`
	MessageEdges []HiveMessageEdge `json:"message_edges,omitempty"`
	WaitEdges    []HiveWaitEdge    `json:"wait_edges,omitempty"`
}

type MentionNode struct {
	Name          string      `json:"name"`
	Group         MemberGroup `json:"group"`
	IsCoordinator bool        `json:"is_coordinator,omitempty"`
	NoMentionPost bool        `json:"no_mention_post,omitempty"`
	JustSent      bool        `json:"just_sent,omitempty"`
	PostCount     int         `json:"post_count"`
}

type MentionEdge struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Count     int    `json:"count"`
	ViaAll    bool   `json:"via_all,omitempty"`
	JustSent  bool   `json:"just_sent,omitempty"`
	HasOppDir bool   `json:"has_opp_dir,omitempty"`
}

type MentionsGraph struct {
	Seq             int           `json:"seq"`
	TotalSeq        int           `json:"total_seq"`
	Nodes           []MentionNode `json:"nodes"`
	Edges           []MentionEdge `json:"edges"`
	AllMentionPosts int           `json:"all_mention_posts"`
}

type TokenUsage struct {
	InputTokens     int64 `json:"input_tokens,omitempty"`
	CacheReadTokens int64 `json:"cache_read_tokens,omitempty"`
	OutputTokens    int64 `json:"output_tokens,omitempty"`
}

type WorkerStepItem struct {
	StepIndex   int    `json:"step_index"`
	Kind        string `json:"kind"`
	Role        string `json:"role"`
	CallID      string `json:"call_id,omitempty"`
	TimestampMs int64  `json:"timestamp_ms,omitempty"`
	Model       string `json:"model,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	Text        string `json:"text,omitempty"`
	ToolName    string `json:"tool_name,omitempty"`
	ToolInput   string `json:"tool_input,omitempty"`
	ToolOutput  string `json:"tool_output,omitempty"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	IsError     bool   `json:"is_error,omitempty"`
	Status      string `json:"status,omitempty"`
}

type WorkerTranscriptPage struct {
	WorkerID      string           `json:"worker_id"`
	WorkerName    string           `json:"worker_name,omitempty"`
	Model         string           `json:"model,omitempty"`
	Status        MemberGroup      `json:"status,omitempty"`
	WorkspaceMode string           `json:"workspace_mode,omitempty"`
	WorkspacePath string           `json:"workspace_path,omitempty"`
	Items         []WorkerStepItem `json:"items"`
	TotalSteps    int              `json:"total_steps"`
	LastStepIndex int              `json:"last_step_index"`
	HasMore       bool             `json:"has_more,omitempty"`
	Usage         TokenUsage       `json:"usage,omitempty"`
}
