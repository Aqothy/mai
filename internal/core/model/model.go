// Package model is maiD's rows and the kernel's inputs and outputs: the types the kernel, the
// store and the hub share.
package model

import (
	"strconv"
	"strings"
)

// IDs are typed so one kind can't be passed where another is meant. Delivery 0, turn 0 and
// generation 0 mean none; a thread with no parent has NoThread.
type (
	ThreadID      int
	ParticipantID int
	InstanceID    int
	ProjectID     int
	ItemID        int // the host's, never one a stored row has
	RequestID     int // the host's, never one a stored row has
	Rev           int // one counter for every change to every row; it only goes up
	DeliveryID    int
	TurnID        int
	Gen           int
	EffectID      int
)

const (
	NoThread  ThreadID      = -1
	NoPart    ParticipantID = -1
	NoProject ProjectID     = -1
)

// DState is a delivery's state.
type DState uint8

const (
	DNone        DState = iota // not created
	DQueued                    // waiting in the thread's queue
	DDispatching               // a Prompt is out; committed before it left
	DAccepted                  // the provider took it
	DUncertain                 // on its way in when its process ended; checked once
	DHeld                      // out of the queue until a person sends it now or deletes it
	DCanceled                  // a person deleted it
)

// HeldWhy says why a message waits for its person.
type HeldWhy uint8

const (
	HeldNo         HeldWhy = iota
	HeldStopped            // it was queued when the person pressed Stop
	HeldNotArrived         // the check found it missing from the agent's own record, or the agent refused it
	HeldMaybe              // it may not have arrived: the agent can't show its history, or the check was cut too
)

// DKind says who a delivery is from.
type DKind uint8

const (
	DPerson   DKind = iota // a person's message
	DBrief                 // a spawn's brief, the child's first message
	DReply                 // a settled child's answer to its parent
	DContinue              // maiD's own Continue after a cut
)

type Delivery struct {
	Thread ThreadID
	To     ParticipantID // fixed when it is queued
	State  DState
	Held   HeldWhy
	// Steer: go next. It joins the running turn where the agent can steer and the turn isn't
	// being stopped; otherwise it goes to the front of the queue.
	Steer bool
	// Stopping: a Stop came while it was on its way in, so it applies to the turn it starts.
	Stopping bool
	// Replaced: the person acted before the agent took this Continue, so it isn't sent again.
	Replaced bool
	Resends  int // times a person sent it again after it was held as missing or unsure
	Turn     TurnID
	Kind     DKind
	From     ThreadID // DReply: the child thread
	// Lo and Hi are the thread's turns (Thread.Log) rendered into the Prompt as handoff
	// context, fixed when it is dispatched and committed with it: if the provider took it, the
	// participant has seen through Hi, whichever way the kernel learns that (acceptance or the
	// check).
	Lo, Hi int
	// Hops: the turns agents started one after another, since a person's message, that lead
	// to the turn this one would start (a brief or a reply: one more than the turn that sent
	// it; a person's message: none; a Continue: as many as the turn it continues).
	Hops int
	Rev  Rev
}

type Turn struct {
	ID          TurnID
	Thread      ThreadID
	Part        ParticipantID
	Running     bool
	Stopping    bool // a Stop applies to this turn until it ends
	Interrupted bool // the interrupt went out; the provider reports the end
	ByAgent     bool // an agent's brief or reply started it: it counts toward MaxRunning
	Seen        int  // the thread's turns its agent had been given or made when it last took a message for it
	Rev         Rev
}

type SState uint8

const (
	SNone SState = iota
	SOpening
	SLive
	SClosing // a release is out; nothing is sent to the session until it answers
)

// Hold says why a thread's queue waits for its person. Holds are ordered: a higher one is
// never replaced by a lower one, and a person's message clears any but HoldFrozen.
type Hold uint8

const (
	HoldNone       Hold = iota
	HoldOpenFailed      // opening or resuming its session failed, or its process ended first
	HoldHops            // agents started HopLimit turns one after another without a person
	HoldCut             // work was cut and maiD won't continue it by itself, or a message didn't arrive
	HoldStopped         // the person's Stop: a rule ends any turn that runs in it
	HoldFrozen          // a self-check failed on a step that touched it; only a rebuild or a delete clears it
)

// Cut is a cut waiting for its one check: whether the agent took the message that was on its
// way in, and whether its last turn finished.
type Cut uint8

const (
	CutNone    Cut = iota
	CutMessage     // a message on its way in was cut; if the agent took it, its turn was cut too
	CutTurn        // a running turn was cut
	// CutCheckOnly: settle the message on its way in, but continue and hold nothing: the
	// person acted after the cut, or had stopped what was cut.
	CutCheckOnly
)

// Thread is a conversation: one queue, one hold, one turn at a time across its participants.
type Thread struct {
	Exists  bool // created, or spawned
	Deleted bool // a tombstone: its sessions are released, and nothing new happens in it
	// Draft: created without a message, and none since. While a client shows it, its session
	// is open, so an agent that can't list its options without one shows them live (Zed opens
	// a session for every new chat); with nothing to lose, the session goes like any quiet one.
	Draft    bool
	Title    string
	Pinned   bool
	Project  ProjectID
	Parts    []ParticipantID // its agents, each with its own session
	Address  ParticipantID   // the participant a message goes to unless it names one
	Queue    []DeliveryID    // open deliveries, oldest first; only the head is dispatching or uncertain
	Hold     Hold
	Parent   ThreadID
	Children []ThreadID    // the threads its agents spawned, in order
	By       ParticipantID // the parent's participant that spawned it: its reply goes there
	Owes     bool          // a reply to the parent is due once this thread settles
	Hops     int           // of its brief, then of the message each turn starts with; 0 once a person sends to it
	// Open: a connected client shows this thread. The edge reports it when the first client
	// starts showing it and when the last one stops; a restart clears it, since connections end
	// with the daemon.
	Open       bool
	LastActive int64    // State.Now when the thread last did or got anything
	Archived   bool     // its sessions are released once quiet, and a cut there waits for its person
	Log        []TurnID // ended turns, in order: what participants hand off to each other
	Origin     Origin   // how its first session opens; its messages wait until it has
	Rev        Rev
	// Its slices are replaced or appended to, never written in place: a step's undo keeps
	// their old headers.
}

// Participant is one agent of a thread, with its own native session.
type Participant struct {
	Thread   ThreadID
	Instance InstanceID
	Slot     int  // the process slot its session runs on
	Removed  bool // taken out of its thread: its session is released once quiet
	Session  SState
	Running  TurnID
	Seen     int // the thread's turns (Thread.Log) its provider has been given or made itself
	// Lost: its session ended on an agent that can't reopen one (ACP without session/load or
	// session/resume), with its own turns among Thread.Log[:Lost]. Its next session starts empty,
	// so its first message hands them over too.
	Lost  int
	Tasks int // background tasks the provider reports running in this session
	// Stale: turns ran on the open session outside maiD (the adapter found the session file
	// changed when maiD sent). The session is reopened, which imports them, before anything
	// is sent; it waits for a running turn or background task to end first.
	Stale bool
	// Refused: the provider refused to release the session, so it had work maiD couldn't see.
	// The warm set and memory pressure skip it until the provider next reports on the session
	// or the clock ticks.
	Refused bool
	Cut     Cut
	CutAt   int64 // when it was cut, or, by a daemon restart, the thread's last activity before (State.ContinueWithin)
	// AutoContinued: maiD sent Continue by itself, and no turn has ended since and the person
	// hasn't acted. A second cut then waits for the person.
	AutoContinued bool
	// Settings: what its session runs with, as its agent last reported. Pending: the person's
	// changes its agent hasn't confirmed, which a rule sends. Each setting stands alone, as in
	// Codex (thread/settings/update) and ACP (session/set_config_option): the last change to
	// it wins, in the order the agent takes them. So the person's change wins over one the
	// agent made before it arrived, and the agent's changes to other settings stay.
	Settings, Pending []Setting
	// PendingTitle: the person renamed the thread and this session has not yet been told.
	// Reconciled when the session is live, so renames made while closed or during a kill
	// reach the provider when the session opens and never deviate from maiD's title.
	PendingTitle bool
	// SessionTitle: the name its session last reported or was given. An adapter repeats it at
	// each open, and a repeat isn't a new naming.
	SessionTitle string
	Rev          Rev
}

// Setting is one of a session's settings. ID and Value are the provider's own (an ACP config
// option, a Codex settings field), so the kernel carries any agent's settings unread. Lists
// of them are sorted by ID.
type Setting struct{ ID, Value string }

type PState uint8

const (
	PDown PState = iota
	PStarting
	PUp
)

// Proc is one process slot. The kernel owns generations: it picks the next one when it
// asks for a start, so events of an older process are recognizably stale.
type Proc struct {
	Instance InstanceID
	Project  ProjectID       // ScopeSession and ScopeInstanceFolder: the folder it launches in; else NoProject
	Parts    []ParticipantID // the sessions it hosts; only appended to
	State    PState
	Gen      Gen
	// KillGen is a Force stop's intent: end generation KillGen. It names a generation, not
	// threads, so nothing a thread does afterwards (a new message, a new turn, a message on
	// its way in) can cancel it or redirect it to the next process.
	KillGen Gen
	// StopGen is a graceful shutdown's intent: end generation StopGen once no session needs
	// it (or after a per-session ERelease closed stdin). Nothing new is sent to StopGen.
	StopGen Gen
	Caps    Caps // as the generation reported them when it started
	Rev     Rev
}

type EKind uint8

const (
	EStart     EKind = iota
	EKill            // close stdin and SIGTERM the scope, SIGKILL what is left after 5 s
	EStop            // polite process shutdown when no session needs it
	EOpen            // open or resume the session; resuming imports turns run outside maiD
	EPrompt          // a message: a new turn, or Steer into the running turn
	EInterrupt       // end the running turn
	ERelease         // end one session gracefully (stdin EOF, thread/unsubscribe, session/close)
	EProbe           // the one check after a cut, against the agent's own record
	EStopTask        // end one background task (Item) without ending the session
	ERespond         // answer Request with its row's Answer
	EConfigure       // set the session's settings to Settings
	ETitle           // the person renamed the thread to Text (Codex thread/name/set, ACP session/set_title)
)

var eKindNames = [...]string{EStart: "Start", EKill: "Kill", EStop: "Stop", EOpen: "Open", EPrompt: "Prompt",
	EInterrupt: "Interrupt", ERelease: "Release", EProbe: "Probe", EStopTask: "StopTask", ERespond: "Respond",
	EConfigure: "Configure", ETitle: "Title"}

func (k EKind) String() string { return name(eKindNames[:], k) }

func name[K ~uint8](names []string, k K) string {
	if int(k) < len(names) {
		return names[k]
	}
	return "kind " + strconv.Itoa(int(k))
}

// Why says what asked for a release.
type Why uint8

const (
	WhyPerson   Why = iota // archive, delete, participant.release, Rebuild
	WhyIdle                // unwatched and idle for IdleAfter
	WhyPressure            // the OS reports memory pressure
	WhyStale               // turns ran outside maiD on the open session: reopen it fresh
	WhyWarm                // more quiet sessions nobody shows than WarmMax: the least recently active
)

// Effect is a command to the world. Every effect carries the generation it targets.
type Effect struct {
	ID       EffectID
	Kind     EKind
	Slot     int
	Gen      Gen
	Part     ParticipantID // the session it is for; NoPart for a process's own effects
	Thread   ThreadID      // Part's
	Delivery DeliveryID
	Turn     TurnID // EInterrupt: the turn to end; EPrompt with Steer: the turn to join
	Steer    bool
	Lo, Hi   int       // EPrompt: the handoff context it carries (Thread.Log[Lo:Hi], others' turns)
	Own      int       // EPrompt: of Part's own turns, it carries those in Thread.Log[Lo:Own], from a session it lost
	Item     ItemID    // EStopTask
	Request  RequestID // ERespond
	Origin   Origin    // EOpen: how a new thread's session opens
	Settings []Setting // EOpen: all the session should have; EConfigure: the person's changes
	Why      Why       // ERelease
	Text     string    // ETitle
}

// Spawn records an agent's spawn by its natural key (the tool call's key): MCP has no
// request sequence, so the key is what makes a retried call create nothing new.
type Spawn struct {
	Key   int
	Child ThreadID
	Rev   Rev
}

// ClientResultWindow is the number of recent command results kept per client for exact
// retry replies; older retries are answered RAlreadyApplied.
const ClientResultWindow = 256

type ClientResult struct {
	Seq    int
	Result Result
	Rev    Rev
}

type Client struct {
	LastSeq int
	Results []ClientResult // up to ClientResultWindow recent results, ascending by Seq; never written in place
	Rev     Rev
}

type ItemKind uint8

const (
	ItemMessage ItemKind = iota
	ItemReasoning
	ItemTool
	ItemTask // a background task the agent started: it may outlive its turn
	ItemExt  // a vendor's own, shown generically
)

type ItemStatus uint8

const (
	ItemRunning ItemStatus = iota
	ItemDone
	ItemFailed
)

// Item is one thing a turn produced. Its fields are replaced as a whole; its text only grows,
// kept as the deltas that made it, so an append costs the delta and the text is joined once,
// when read.
type Item struct {
	Exists bool // false only in a step's undo: the step made it
	Thread ThreadID
	Part   ParticipantID
	Turn   TurnID
	Kind   ItemKind
	Status ItemStatus
	Fields string   // the adapter's other fields (a tool's input, a title, an exit code), opaque here
	Segs   []string // the text's deltas, in order; only appended to
	Len    int      // the text's length in UTF-8 bytes: where the next append starts
	// MetaRev is the revision of the last change to the fields; Rev, of the last change of any
	// kind.
	MetaRev Rev
	Rev     Rev
}

// Text joins the item's text.
func (it Item) Text() string { return strings.Join(it.Segs, "") }

type ReqKind uint8

const (
	ReqPermission ReqKind = iota
	ReqQuestion
)

type ReqState uint8

const (
	ReqOpen      ReqState = iota // waiting for an answer
	ReqAnswering                 // the answer is out
	ReqClosed                    // answered, withdrawn, or gone with its session
)

// Cancelled is the answer Stop gives an open request: an agent waiting on an answer can't end
// its turn.
const Cancelled = "cancelled"

// Request is an agent's question to its person: a permission, or a question.
type Request struct {
	Exists bool
	Thread ThreadID
	Part   ParticipantID
	Turn   TurnID
	Kind   ReqKind
	State  ReqState
	Answer string // set once: the person's, or Cancelled
	Rev    Rev
}

type OriginKind uint8

const (
	OriginNew    OriginKind = iota
	OriginFork              // the turns of From's thread through From's turn At
	OriginImport            // native session Key, adopted
)

// Via is how a fork's or an import's first session opened.
type Via uint8

const (
	ViaPending Via = iota // not yet
	ViaNative             // the provider forked From's session, or adopted Key
	ViaHistory            // a fork's new session, given the copied turns as handoff
)

// Origin is what a thread starts from. A fork copies its source's turns through At into its
// Log. Its first session asks the provider to fork From's session natively when the same
// provider can fork, and otherwise, or when the provider says it can't, opens a new session
// that its first message hands the copied turns to. An import adopts a native session, and one
// that fails deletes its thread, as in Codex and Claude.
type Origin struct {
	Kind OriginKind
	From ParticipantID
	At   TurnID
	Key  string
	Via  Via
}

// Scope says how an instance's provider hosts sessions in processes.
type Scope uint8

const (
	ScopeSession        Scope = iota // a process per session (Claude Code)
	ScopeInstance                    // one process for every session of the instance (Codex's app-server)
	ScopeInstanceFolder              // one process per instance and project folder (ACP agents)
)

// Caps are what a process's agent can do. A process reports them when it starts: an ACP
// agent in its initialize response, Claude Code and Codex from their adapter's descriptor. An
// upgraded agent can report others, so they belong to the process, not the instance.
type Caps struct {
	Steer     bool // takes a message into its running turn (Claude Code, Codex)
	Resumable bool // reopens a released session (resume, load)
	NoHistory bool // can't show its history (ACP v1), so a cut can't be checked
	StopTask  bool // ends one background task without ending its session
	Fork      bool // copies a session through a given turn (Codex thread/fork, Claude fork_session)
}

// Instance is a provider and its launch settings.
type Instance struct {
	Exists   bool
	Provider string // the adapter's name: sessions fork natively only within one provider
	Scope    Scope
	Slot     int // ScopeInstance: its process slot
	Settings string
	Rev      Rev
}

// Project is a folder threads work in.
type Project struct {
	Exists bool
	Name   string
	Path   string
	Rev    Rev
}

// Row names a collection of rows. Threads, instances and projects are in the global scope;
// participants, deliveries and turns in their thread's; processes, clients and spawns are the
// kernel's own, never sent to a client.
type Row uint8

const (
	RowThread Row = iota
	RowPart
	RowDelivery
	RowTurn
	RowProc
	RowClient
	RowSpawn
	RowInstance
	RowProject
	RowItem    // in its thread's scope
	RowRequest // in its thread's scope
)

type Op uint8

const (
	OpPut    Op = iota
	OpDelete    // a tombstone: a deleted thread's, which ends its scope
	OpAppend    // an item's text grew from Offset: the row's other fields are unchanged
)

// Change says a row has a new value, at revision Rev: the store persists it and the hub sends
// it to the row's scope.
type Change struct {
	Rev    Rev
	Row    Row
	Key    int // the row's index in its collection
	Op     Op
	Item   *Item  // OpPut of an item: its row but for the text, since the kernel drops an item that ended
	Offset int    // OpAppend: where the appended text starts, in UTF-8 bytes
	Text   string // OpAppend: the appended text delta (empty on redacted replays)
}

// Inputs.

type IKind uint8

const (
	ICommand IKind = iota
	IAgent         // a command from an agent principal (MCP), fenced by its session's process
	IEvent
	IProcStarted
	IProcExited
	IRecovered
	ITick     // the clock moved on to At
	IPressure // the OS reports memory pressure (polled while it lasts)
	IView     // a client opened or closed a thread (Open)
)

var iKindNames = [...]string{ICommand: "Command", IAgent: "AgentCall", IEvent: "Event", IProcStarted: "ProcStarted",
	IProcExited: "ProcExited", IRecovered: "Recovered", ITick: "Tick", IPressure: "Pressure", IView: "View"}

func (k IKind) String() string { return name(iKindNames[:], k) }

type CKind uint8

const (
	CSend    CKind = iota // thread.send to participant Part; Steer is its mode
	CStop                 // thread.stop; Tree: Stop all, Force: Force stop
	CSendNow              // delivery.send: a held or queued message goes next
	CCancel               // delivery.cancel: a person deletes a held or queued message
	CRebuild              // a frozen thread is rebuilt from the agent's own history
	// thread.spawn: participant Part's thread gets child Thread, with an agent of Instance, and
	// Part gets its answer. From an agent (IAgent), Key is its call's natural key.
	CSpawn
	CUpdate         // thread.update: the Fields given, of Text (title), Pin and Archive
	CCreate         // thread.create: Thread, with a participant on Instance and, if Delivery, its first message
	CDelete         // thread.delete: Thread and every thread under it
	CHandoff        // thread.handoff: messages to Thread go to Part unless they name one
	CMove           // delivery.move: Delivery moves to Index among the queued messages
	CPartAdd        // participant.add: an agent of Instance joins Thread
	CPartRemove     // participant.remove: Part leaves its thread
	CPartRelease    // participant.release: Part's session ends now
	CProjectAdd     // project.add: Project, named Text, at Path
	CProjectUpdate  // project.update: Project's name (Text) and Path
	CProjectRemove  // project.remove
	CInstanceAdd    // instance.add: Instance, hosting sessions by Scope, with Settings in Text
	CInstanceUpdate // instance.update: Instance's settings (Text)
	CInstanceRemove // instance.remove: refused while a participant uses it
	CItemStop       // item.stop: end one background task, where the agent can (Caps.StopTask)
	CAnswer         // request.answer: Text answers Request, once
	CConfig         // participant.config: the person changes Part's Settings
	CFork           // thread.fork: new thread Thread on Instance, titled Text, from the turns through Turn, with Settings and, if Delivery, its first message
	CImport         // thread.import: new thread Thread adopts the native session Text of Instance
)

var cKindNames = [...]string{CSend: "send", CStop: "stop", CSendNow: "sendNow", CCancel: "cancel", CRebuild: "rebuild",
	CSpawn: "spawn", CUpdate: "update", CCreate: "create", CDelete: "delete", CHandoff: "handoff", CMove: "move",
	CPartAdd: "partAdd", CPartRemove: "partRemove", CPartRelease: "partRelease", CProjectAdd: "projectAdd",
	CProjectUpdate: "projectUpdate", CProjectRemove: "projectRemove", CInstanceAdd: "instanceAdd",
	CInstanceUpdate: "instanceUpdate", CInstanceRemove: "instanceRemove", CItemStop: "itemStop", CAnswer: "answer",
	CConfig: "config", CFork: "fork", CImport: "import"}

func (k CKind) String() string { return name(cKindNames[:], k) }

// Fields says which fields a thread.update sets.
type Fields uint8

const (
	FieldTitle Fields = 1 << iota
	FieldPin
	FieldArchive
)

type EvKind uint8

const (
	EvOpened EvKind = iota
	EvAccepted
	EvRejected // the Prompt wasn't taken: its turn had ended or takes none (a steer), Stale, or refused
	EvTurnStarted
	EvTurnEnded
	EvDone
	EvFailed
	EvProbed
	EvItem          // ItemUpsert: Item of turn Turn, of ItemKind, with Status and Fields in Text
	EvAppend        // ItemAppend: Text extends Item's text
	EvRequest       // RequestOpened: Request of turn Turn, of ReqKind
	EvRequestClosed // RequestClosed: the agent withdrew Request, or its turn ended
	EvConfig        // ConfigChanged: the agent itself changed some of its session's Settings
	EvTitle         // the agent named its session Text; the latest name, its or the person's, is the title
)

var evKindNames = [...]string{EvOpened: "Opened", EvAccepted: "Accepted", EvRejected: "Rejected",
	EvTurnStarted: "TurnStarted", EvTurnEnded: "TurnEnded", EvDone: "Done", EvFailed: "Failed", EvProbed: "Probed",
	EvItem: "Item", EvAppend: "Append", EvRequest: "Request",
	EvRequestClosed: "RequestClosed", EvConfig: "Config", EvTitle: "Title"}

func (k EvKind) String() string { return name(evKindNames[:], k) }

type Probe uint8

// The check's answer about the message on its way in, from the agent's own record.
const (
	ProbeUnknown  Probe = iota // the check gave no answer
	ProbeTaken                 // the record has the message
	ProbeNotTaken              // the record doesn't
)

type Input struct {
	Kind     IKind
	At       int64 // wall-clock time in ms; 0 leaves Now unchanged
	Client   int
	Seq      int
	Cmd      CKind
	Thread   ThreadID
	Part     ParticipantID // CSend's recipient; an event's session; an agent command's caller
	Delivery DeliveryID
	Slot     int
	Gen      Gen
	Ev       EvKind
	Effect   EffectID
	Turn     TurnID
	Probe    Probe
	Finished bool // EvProbed: the agent's record shows its last turn ended
	Stale    bool // EvRejected: the session changed outside maiD since its last turn here
	Key      int
	Open     bool // IView
	Steer    bool // CSend: the mode
	Tree     bool // CStop: Stop all
	Force    bool // CStop: Force stop
	Archive  bool // CUpdate
	Pin      bool // CUpdate
	Fields   Fields
	Text     string
	TextLen  int // EvAppend (redacted journal replay): byte length when Text is omitted
	Path     string
	Index    int
	Instance InstanceID
	Project  ProjectID
	Scope    Scope
	Provider string // CInstanceAdd
	Caps     Caps   // IProcStarted
	// Settings: CConfig, the person's changes; EvOpened and EvConfig, what the agent reports.
	Settings []Setting
	Item     ItemID
	ItemKind ItemKind
	Status   ItemStatus
	Request  RequestID
	ReqKind  ReqKind
}

type Result uint8

const (
	ROK             Result = iota
	RAlreadyApplied        // seq <= LastSeq and older than ClientResultWindow
	ROutOfOrder
	RInvalid
	RFrozen // the thread is frozen; recorded as the command's result, so retries stop
)

type Reply struct {
	Client int
	Seq    int
	Result Result
	Rev    Rev
	Replay bool // answered from a previously applied command (<= LastSeq)
}

// Batch is what a step produces. The caller commits the state, then releases the batch.
type Batch struct {
	Rev     Rev      // the last revision assigned in this batch
	Changes []Change // in revision order
	Effects []Effect
	Replies []Reply
	Wake    int64 // earliest Now when a rule may next fire on time alone (idle release); 0 = never
}
