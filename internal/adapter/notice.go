package adapter

// Notice is what an item of kind ItemNotice tells its person, such as a warning, or that the agent tries something
// again. The item's row has it as JSON, for clients to show; the core doesn't read it, nor do other agents. One that
// runs tells of what goes on now, and is hidden once that is over.
type Notice struct {
	Level Level  `json:"level"`
	Text  string `json:"text"`
}

// Level says how a notice shows.
type Level string

const (
	Note    Level = "note" // a gray line
	Warning Level = "warning"
	Error   Level = "error"
)
