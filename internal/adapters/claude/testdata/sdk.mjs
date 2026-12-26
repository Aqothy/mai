// Runs a script of sdk_test.go through the official Agent SDK: node sdk.mjs <the SDK> <the program> <the script>.
import { pathToFileURL } from "node:url"

const [sdk, program, script] = process.argv.slice(2)
const { query } = await import(pathToFileURL(sdk))
const { resume, session, steps } = JSON.parse(script)
process.stdin.resume().on("end", () => process.exit(1)) // the test has ended

// What happens waits here for the step that waits for it.
const happened = {}
const waiting = {}
const happens = (what, x) => (waiting[what] ? (waiting[what](x), delete waiting[what]) : (happened[what] ??= []).push(x))
const next = what => (happened[what]?.length ? happened[what].shift() : new Promise(done => (waiting[what] = done)))

async function* input() {
  for (;;) {
    const { message, sent } = await next("message")
    if (!message) return
    yield message
    sent() // it comes back for more once it has written that
  }
}
const send = message => new Promise(sent => happens("message", { message, sent }))

const q = query({
  prompt: input(),
  options: {
    pathToClaudeCodeExecutable: program,
    env: process.env,
    ...(resume ? { resume: session } : { sessionId: session }),
    systemPrompt: { type: "preset", preset: "claude_code" },
    includePartialMessages: true,
    includeHookEvents: true,
    perTaskStopAffordance: true,
    hooks: { Stop: [{ hooks: [async () => ({})] }] },
    canUseTool: (_, input, { suggestions }) =>
      new Promise(answer =>
        happens("ask", x => {
          if (x.behavior === "allow") x = { ...x, updatedInput: x.updatedInput ?? input }
          if (x.updatedPermissions) x.updatedPermissions = suggestions
          answer(x)
        }),
      ),
    // It has no options for these.
    extraArgs: { "replay-user-messages": null, "thinking-display": "summarized" },
  },
})
const over = (async () => {
  for await (const m of q) {
    console.log("  ", m.type, m.subtype ?? m.event?.type ?? "")
    if (m.type === "result") happens("result")
    else if (m.type === "stream_event" && m.event.type === "content_block_delta" && m.event.delta.type === "text_delta") happens("text")
  }
})()

await q.initializationResult()
for (const s of steps) {
  console.log(JSON.stringify(s)) // how far it gets
  if (s.message) await send(s.message)
  else if (s.wait) await next(s.wait)
  else if (s.answer) (await next("ask"))(s.answer)
  else if (s.late) {
    const answer = await next("ask")
    await q.interrupt({ cancelQueued: true })
    await next("result")
    answer(s.late)
  }
  else if (s.interrupt) {
    const answer = s.interrupt.answer && (await next("ask"))
    const stopped = q.interrupt({ cancelQueued: true })
    answer?.(s.interrupt.answer)
    await stopped
  }
}
send(null)
await over.catch(() => {}) // the last reply was stopped, which the SDK throws
process.exit()
