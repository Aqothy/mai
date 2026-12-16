// Package kernel is maiD's deterministic kernel. It covers client
// command sequences, threads and their participants, deliveries, turns, Stop and Force stop,
// crashes and the one automatic Continue, sessions, provider processes with generations, idle
// release, and the orchestration rules on top of them: spawns keyed by the agent's natural
// key, replies when a child settles, and handoff context per participant.
//
// It does no I/O and reads no clock: time comes in as ticks. Step is a pure function of
// (state, input), so the model checker in ./check runs this exact code through every
// interleaving.
package kernel

import "slices"

// IDs are typed so one kind can't be passed where another is meant. Delivery 0, turn 0 and
// generation 0 mean none; a thread with no parent has NoThread.
type (
	ThreadID      int
	ParticipantID int
	Rev           int // one counter for every change to every row; it only goes up
	DeliveryID    int
	TurnID        int
	Gen           int
	EffectID      int
)

const (
	NoThread ThreadID      = -1
	NoPart   ParticipantID = -1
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
	HeldNotArrived         // the check found it missing from the agent's own record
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
	Steer   bool
	Resends int // times a person sent it again after it was held as missing or unsure
	Turn    TurnID
	Kind    DKind
	From    ThreadID // DReply: the child thread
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
	HoldFrozen          // a self-check failed on a step that touched it; only Rebuild clears it
)

// Cut is a cut waiting for its one check: whether the agent took the message that was on its
// way in, and whether its last turn finished.
type Cut uint8

const (
	CutNone    Cut = iota
	CutMessage     // a message on its way in was cut; if the agent took it, its turn was cut too
	CutTurn        // a running turn was cut
	// CutCheckOnly: settle the message on its way in, but continue and hold nothing: the
	// person acted after the cut, or ended the process with their own Force stop.
	CutCheckOnly
)

// Thread is a conversation: one queue, one hold, one turn at a time across its participants.
type Thread struct {
	Exists bool            // roots exist from the start; a child once spawned
	Parts  []ParticipantID // its agents, each with its own session
	Queue  []DeliveryID    // open deliveries, oldest first; only the head is dispatching or uncertain
	Hold   Hold
	Force  bool // shown as force-stopped; the kill itself is the process's (Proc.KillGen)
	Parent ThreadID
	By     ParticipantID // the parent's participant that spawned it: its reply goes there
	Owes   bool          // a reply to the parent is due once this thread settles
	Hops   int           // its latest turn's (Delivery.Hops); a turn the provider starts keeps them
	// Open: a connected client shows this thread. The edge reports it; it isn't durable,
	// since connections end with the daemon.
	Open       bool
	LastActive int      // State.Now when the thread last did or got anything
	Archived   bool     // its sessions are released once quiet, and a cut there waits for its person
	Log        []TurnID // ended turns, in order: what participants hand off to each other
	Rev        Rev
	// Its slices are replaced or appended to, never written in place: a step's undo keeps
	// their old headers.
}

// Participant is one agent of a thread, with its own native session.
type Participant struct {
	Thread  ThreadID
	Session SState
	Running TurnID
	Seen    int // the thread's turns (Thread.Log) its provider has been given or made itself
	Tasks   int // background tasks the provider reports running in this session
	// Stale: turns ran on the open session outside maiD (the adapter found the session file
	// changed when maiD sent). The session is reopened, which imports them, before anything
	// is sent; it waits for a running turn or background task to end first.
	Stale bool
	// ForceGen: the process generation the thread's Force stop named for this session. Its
	// end is the person's doing, not a cut, so a message sent during the kill goes to the next
	// process.
	ForceGen Gen
	Cut      Cut
	CutAt    int // the thread's last activity before the cut (State.ContinueWithin)
	// AutoContinued: maiD sent Continue by itself, and no turn has ended since and the person
	// hasn't acted. A second cut then waits for the person.
	AutoContinued bool
	Rev           Rev
}

type PState uint8

const (
	PDown PState = iota
	PStarting
	PUp
)

// Proc is one process slot. The kernel owns generations: it picks the next one when it
// asks for a start, so events of an older process are recognizably stale.
type Proc struct {
	State PState
	Gen   Gen
	// KillGen is a Force stop's intent: end generation KillGen. It names a generation, not
	// threads, so nothing a thread does afterwards (a new message, a new turn, a message on
	// its way in) can cancel it or redirect it to the next process.
	KillGen Gen
	// StopGen is a graceful shutdown's intent: end generation StopGen once no session needs
	// it (or after a per-session ERelease closed stdin). Nothing new is sent to StopGen.
	StopGen Gen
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
)

func (k EKind) String() string {
	return [...]string{"Start", "Kill", "Stop", "Open", "Prompt", "Interrupt", "Release", "Probe"}[k]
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
	Lo, Hi   int // EPrompt: the handoff context it carries (Thread.Log[Lo:Hi], others' turns)
	Why      Why // ERelease
}

// Spawn records an agent's spawn by its natural key (the tool call's key): MCP has no
// request sequence, so the key is what makes a retried call create nothing new.
type Spawn struct {
	Key   int
	Child ThreadID
	Rev   Rev
}

type Client struct {
	LastSeq int
	Rev     Rev
}

// Row names a collection of rows. Threads are in the global scope; participants, deliveries
// and turns in their thread's; processes, clients and spawns are the kernel's own, never sent
// to a client.
type Row uint8

const (
	RowThread Row = iota
	RowPart
	RowDelivery
	RowTurn
	RowProc
	RowClient
	RowSpawn
)

// Change says a row has a new value, at revision Rev: the store persists it and the hub sends
// it to the row's scope.
type Change struct {
	Rev Rev
	Row Row
	Key int // the row's index in its collection
}

type State struct {
	Threads    []Thread
	Parts      []Participant
	Deliveries []Delivery // index is the delivery ID; 0 unused
	Turns      []Turn
	Procs      []Proc
	Inflight   []Effect
	Clients    []Client
	Spawns     []Spawn
	NextEffect EffectID
	Shared     bool // one process for every session (Codex app-server); else one per session (Claude Code)
	V1Stop     bool // today's rule: Stop interrupts what runs at that instant, and nothing later
	Resumable  bool // the provider can reopen a released session (resume, load)
	NoHistory  bool // the agent can't show its history (ACP v1): a cut can't be checked
	Steer      bool // the agent takes a message into its running turn (Claude Code, Codex)
	IdleAfter  int  // release an unwatched idle session after this many ticks; 0 = never
	WarmMax    int  // quiet sessions no client shows kept open at most; 0 = no bound
	// ContinueWithin: a cut older than this many ticks isn't continued by itself (Claude's
	// app uses 24 hours); 0 = no limit.
	ContinueWithin int
	// The tree's ceilings, 0 = none: how many levels below its root a thread may spawn into,
	// how many turns agents started may run in a tree at once, and how many turns agents may
	// start one after another without a person.
	MaxDepth, MaxRunning, HopLimit int
	Now                            int // ticks so far
	Rev                            Rev // the last revision assigned

	dirty dirty // during a step only
	undo  undo  // the last step's pre-images
}

// New makes a state with the given root threads, each with one participant (participant i
// on thread i), client-made delivery IDs 1..deliveries, and clients.
func New(threads, deliveries, clients int, shared bool) State {
	s := State{
		Deliveries: make([]Delivery, deliveries+1),
		Clients:    make([]Client, clients),
		Shared:     shared,
	}
	if shared {
		s.Procs = make([]Proc, 1)
	}
	for t := range ThreadID(threads) {
		s.Threads = append(s.Threads, Thread{Exists: true, Parent: NoThread, By: NoPart})
		s.AddPart(t)
	}
	return s
}

// AddPart adds a participant to t, with a process slot of its own unless processes are shared.
func (s *State) AddPart(t ThreadID) ParticipantID {
	p := ParticipantID(len(s.Parts))
	s.Parts = append(s.Parts, Participant{Thread: t})
	s.thread(t).Parts = append(s.Threads[t].Parts, p)
	if !s.Shared {
		s.Procs = append(s.Procs, Proc{})
	}
	return p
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
	ITick     // the clock moved on by one tick (the daemon passes wall time; the model counts)
	IPressure // the OS reports memory pressure (polled while it lasts)
	IView     // a client opened or closed a thread (Open)
)

type CKind uint8

const (
	CSend    CKind = iota // thread.send to participant Part; Steer is its mode
	CStop                 // thread.stop; Tree: Stop all, Force: Force stop
	CSendNow              // delivery.send: a held or queued message goes next
	CCancel               // delivery.cancel: a person deletes a held or queued message
	CRebuild              // a frozen thread is rebuilt from the agent's own history
	CSpawn                // IAgent: participant Part spawns a child; Key is the call's natural key
	CArchive              // thread.update's archive: Archive says whether it is archived
)

type EvKind uint8

const (
	EvOpened EvKind = iota
	EvAccepted
	EvRejected // the Prompt wasn't taken: the turn had ended (a steer), or Stale
	EvTurnStarted
	EvTurnEnded
	EvDone
	EvFailed
	EvProbed
	EvTaskStarted
	EvTaskEnded
)

type Probe uint8

// The check's answer about the message on its way in, from the agent's own record.
const (
	ProbeTaken    Probe = iota // the record has the message
	ProbeNotTaken              // the record doesn't
)

type Input struct {
	Kind     IKind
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
	Archive  bool // CArchive
}

type Result uint8

const (
	ROK Result = iota
	RDuplicate
	ROutOfOrder
	RInvalid
	RFrozen // the thread is frozen; recorded as the command's result, so retries stop
)

type Reply struct {
	Client int
	Seq    int
	Result Result
}

// Batch is what a step produces. The caller commits the state, then releases the batch.
type Batch struct {
	Rev     Rev      // the last revision assigned in this batch
	Changes []Change // in revision order
	Effects []Effect
	Replies []Reply
}

// Clone returns a deep copy; the checker branches on it.
func (s State) Clone() State {
	c := s
	c.Threads = make([]Thread, len(s.Threads))
	for i, th := range s.Threads {
		th.Parts = slices.Clone(th.Parts)
		th.Queue = slices.Clone(th.Queue)
		th.Log = slices.Clone(th.Log)
		c.Threads[i] = th
	}
	c.Parts = slices.Clone(s.Parts)
	c.Deliveries = slices.Clone(s.Deliveries)
	c.Turns = slices.Clone(s.Turns)
	c.Procs = slices.Clone(s.Procs)
	c.Inflight = slices.Clone(s.Inflight)
	c.Clients = slices.Clone(s.Clients)
	c.Spawns = slices.Clone(s.Spawns)
	c.undo = undo{}
	return c
}
