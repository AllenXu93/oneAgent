package gatewayapi

// AssistantRequest never carries an owner. Local model discovery and save accept Config. ID is the
// client's stable idempotency key for create and send, not a thread ID.
type AssistantRequest struct {
	HostID      string            `json:"host_id,omitempty"`
	CWD         string            `json:"cwd,omitempty"`
	Cursor      string            `json:"cursor,omitempty"`
	AllSessions bool              `json:"all_sessions,omitempty"`
	Share       bool              `json:"share,omitempty"`
	After       int64             `json:"after,omitempty"`
	Scope       string            `json:"scope,omitempty"`
	Avatar      int               `json:"avatar,omitempty"`
	Profile     *AssistantProfile `json:"profile,omitempty"`
	Config      *AssistantChange  `json:"config,omitempty"`
	Op          string            `json:"op"`
	ThreadID    string            `json:"thread_id,omitempty"`
	ID          string            `json:"id,omitempty"`
	Text        string            `json:"text,omitempty"`
	Before      int64             `json:"before,omitempty"`
}

type AssistantProfile struct {
	File    string `json:"file"`
	Body    string `json:"body"`
	Version string `json:"version"`
}

type AssistantChange struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Model   string `json:"model"`
	APIKey  string `json:"api_key,omitempty"`
}

// Separate response type so a credential cannot be serialized back.
type AssistantSettings struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Model   string `json:"model"`
	KeySet  bool   `json:"key_set"`
}

// AssistantOverview is scoped to the current conversation. Items are a
// bounded preview. Count also includes entries outside that preview.
type AssistantOverviewItem struct {
	Detail  string `json:"detail,omitempty"`
	Checked int64  `json:"checked,omitempty"`
	Failed  bool   `json:"failed,omitempty"`
	ID      string `json:"id"`
	Label   string `json:"label"`
	State   string `json:"state"`
	Due     int64  `json:"due,omitempty"`
}
type AssistantOverviewGroup struct {
	Count int                     `json:"count"`
	Items []AssistantOverviewItem `json:"items"`
}
type AssistantOverview struct {
	Memories AssistantOverviewGroup `json:"memories"`
	Tasks    AssistantOverviewGroup `json:"tasks"`
	Todos    AssistantOverviewGroup `json:"todos"`
	Watches  AssistantOverviewGroup `json:"watches"`
	Runs     AssistantOverviewGroup `json:"runs"`
	Alarms   AssistantOverviewGroup `json:"alarms"`
}

type AssistantAlert struct {
	HostID string `json:"-"`
	ID     int64  `json:"id"`
	Thread string `json:"thread"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	At     int64  `json:"at"`
}
type AssistantAlerts struct {
	Scope string           `json:"scope"`
	Next  int64            `json:"next"`
	Items []AssistantAlert `json:"items"`
}

type AssistantHost struct {
	ID        string `json:"id"`
	Machine   string `json:"machine"`
	Local     bool   `json:"local,omitempty"`
	Connected bool   `json:"connected,omitempty"`
	Shared    bool   `json:"shared,omitempty"`
	Model     string `json:"model,omitempty"`
	Ready     bool   `json:"ready,omitempty"`
}
type AssistantDirectory struct {
	Path    string   `json:"path"`
	Parent  string   `json:"parent"`
	Entries []string `json:"entries"`
	Next    string   `json:"next,omitempty"`
}
type AssistantSnapshot struct {
	Models     []string            `json:"models,omitempty"`
	Model      string              `json:"model,omitempty"`
	ModelReady bool                `json:"model_ready,omitempty"`
	Hosts      []AssistantHost     `json:"hosts,omitempty"`
	Host       *AssistantHost      `json:"host,omitempty"`
	Directory  *AssistantDirectory `json:"directory,omitempty"`
	Legacy     bool                `json:"legacy,omitempty"`
	Alerts     *AssistantAlerts    `json:"alerts,omitempty"`
	Profile    *AssistantProfile   `json:"profile,omitempty"`
	Overview   *AssistantOverview  `json:"overview,omitempty"`
	Local      bool                `json:"-"` // desktop-only presentation flag
	Enabled    bool                `json:"enabled"`
	Settings   *AssistantSettings  `json:"settings,omitempty"`
	Name       string              `json:"name"`
	Threads    []AssistantThread   `json:"threads"`
	ThreadID   string              `json:"thread_id"`
	Messages   []AssistantMessage  `json:"messages"`
	More       bool                `json:"more"`
}

type AssistantThread struct {
	CWD         string `json:"cwd,omitempty"`
	AllSessions bool   `json:"all_sessions,omitempty"`
	Avatar      int    `json:"avatar,omitempty"`
	Preview     string `json:"preview,omitempty"`
	TodoCount   int    `json:"todo_count,omitempty"`
	WatchCount  int    `json:"watch_count,omitempty"`
	Attention   int    `json:"attention,omitempty"`
	NextAlarm   int64  `json:"next_alarm,omitempty"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Updated     int64  `json:"updated"`
	Archived    bool   `json:"archived"`
	Pending     bool   `json:"pending"`
	// Independent of unanswered messages. Older hosts omit both counters.
	ActiveRuns  int `json:"active_runs"`
	WaitingRuns int `json:"waiting_runs"`
}

type AssistantOperation struct {
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Status string `json:"status"`
}

type AssistantSource struct {
	TurnID string `json:"turn_id,omitempty"`
	Ref    string `json:"ref"`
	Title  string `json:"title,omitempty"`
}
type AssistantMessage struct {
	Sources    []AssistantSource    `json:"sources,omitempty"`
	Reading    string               `json:"reading,omitempty"`
	Operations []AssistantOperation `json:"operations,omitempty"`
	ID         string               `json:"id"`
	Seq        int64                `json:"seq"`
	At         int64                `json:"at"`
	Text       string               `json:"text"`
	Reply      string               `json:"reply"`
	Pending    bool                 `json:"pending"`
	Kind       string               `json:"kind,omitempty"`
	Status     string               `json:"status,omitempty"`
	Stage      string               `json:"stage,omitempty"`
	Ahead      int                  `json:"ahead"`
}
