// super-badger's opencode (>= 2.2) server plugin.
//
// 1. Context limits. opencode gives a custom model it knows nothing about a
//    200k context, so it never compacts in time on a 32k local engine and the
//    request overflows. Every badger provider points at a llama.cpp or Strata
//    server - which one can change at runtime, and so can its context
//    (`nixllm context N`, `nixstrata context N`). Both answer GET /props with
//    default_generation_settings.n_ctx; this plugin probes that and sets each
//    provider's models' limit.context / limit.output, reloading the model
//    registry only when a value changes. super-badger's per-model overrides
//    (GET <superbadgerURL>/internal/limits) win over detection.
//
// 2. Compaction that can't get stuck. opencode checks its summary against a
//    template; a summary that misses it fails the compaction, and every later
//    prompt retries and fails the same way. opencode's own summary goes first
//    (it reuses the prompt cache, which matters on local engines). When it
//    fails, this plugin compacts the session again at once, writing that
//    summary itself: a tool-less generate call over the flattened transcript,
//    trimmed to fit, with a template heading guaranteed (a hook-supplied
//    summary is recorded as-is). If even that fails, super-badger rolls the
//    station over to a new session.
//
// 3. super-badger's agent tools (show_image, decode_image, ...; see
//    server/station/tools.go). This plugin knows nothing about any
//    of them: it registers whatever GET <superbadgerURL>/internal/tools lists
//    (name, description, JSON Schema input) and relays each call to
//    POST <superbadgerURL>/internal/tools/<name>, which does the work and
//    answers {content, metadata} or {error}. Which tools are on, and their
//    settings (endpoints, models), live in super-badger and are edited in
//    the app; a change shows up here on the next poll.
//
// 4. The image model behind opencode's own image tool (generate_image,
//    offered while an image model exists). It's set up in the app: this
//    plugin registers whatever GET <superbadgerURL>/internal/image-model
//    returns as a provider with one image model, and nothing when it returns
//    null, which takes opencode's image tool away with it. opencode's own
//    catalog image models (opencode.ai's cloud ones) are dropped: without a
//    pinned model opencode's tool takes the first image model it finds, and
//    that would otherwise send prompts to the cloud. (An image model declared
//    in opencode's config stays; that's an explicit choice.)
//
// 5. Background commands. opencode waits for every tool call of a step before
//    the next one, so a slow build stalls the agent. This plugin tells a
//    station's agent (not its subagents) to run slow commands in the
//    background, and tells super-badger (POST <superbadgerURL>/internal/idle)
//    which jobs a session leaves running when it goes idle, so waiting for a
//    build doesn't alert as "finished". super-badger itself moves commands
//    that run long to the background (server/station/background.go).
//
// Options (opencode.json `plugins: [{ package, options }]`), all optional:
//   superbadgerURL   e.g. "http://127.0.0.1:8081" - per-model overrides and tools
//   tokenFile        file holding the bearer token for /internal/*
//   providers        provider IDs to probe (default: every openai-compatible one but "opencode")
//   probeIntervalMs  default 10000
//   maxOutput        cap for the derived output limit, default 8192
//   backgroundGuidance  false: leave the advice of 5 out of the prompt
import { Plugin } from "@opencode/plugin"
import { readFileSync } from "node:fs"

// The image model super-badger has set up (GET /internal/image-model).
interface ImageModel {
  providerID: string
  package: string
  baseURL: string
  apiKey: string
  modelID: string
  name: string
}

// A tool as super-badger lists it (GET /internal/tools).
interface ToolDef {
  name: string
  description: string
  input: Record<string, unknown> // JSON Schema
}

const isToolDef = (t: any): t is ToolDef =>
  typeof t?.name === "string" && /^[a-zA-Z0-9_-]+$/.test(t.name) && typeof t.description === "string" && typeof t.input === "object"
import {
  BACKGROUND_GUIDANCE,
  type Overrides,
  PROBE_TIMEOUT_MS,
  cachedContext,
  SUMMARY_PROMPT,
  debug,
  effectiveLimit,
  ensureTemplate,
  fitTranscript,
  flatten,
  idleJobs,
  probeContext,
  rows,
  shouldProbe,
} from "./lib.ts"

export default Plugin.define({
  id: "superbadger",
  async setup(ctx) {
    const opts = (ctx.options ?? {}) as Record<string, unknown>
    const interval = Number(opts.probeIntervalMs) > 0 ? Number(opts.probeIntervalMs) : 10_000
    const maxOutput = Number(opts.maxOutput) > 0 ? Number(opts.maxOutput) : 8_192
    const sbURL = typeof opts.superbadgerURL === "string" ? opts.superbadgerURL.replace(/\/$/, "") : undefined
    const tokenFile = typeof opts.tokenFile === "string" ? opts.tokenFile : undefined
    const only = Array.isArray(opts.providers) ? new Set(opts.providers.map(String)) : undefined

    // ---- limits ----

    let byProvider = new Map<string, number | undefined>() // provider -> detected n_ctx
    let overrides: Overrides = {}
    let lastStatus = 200 // of the last /internal/limits answer

    const sbHeaders = (): Record<string, string> => {
      const token = tokenFile ? readFileSync(tokenFile, "utf8").trim() : undefined
      return token ? { authorization: `Bearer ${token}` } : {}
    }

    const loadOverrides = async (): Promise<Overrides> => {
      if (!sbURL) return {}
      try {
        const res = await fetch(`${sbURL}/internal/limits`, {
          signal: AbortSignal.timeout(PROBE_TIMEOUT_MS),
          headers: sbHeaders(),
        })
        if (!res.ok) {
          // Logged once per status, not every poll: a 403 here means
          // super-badger doesn't see this request as coming from its own host,
          // so overrides set in the app never apply.
          if (res.status !== lastStatus) console.error(`superbadger: GET ${sbURL}/internal/limits: HTTP ${res.status}; keeping current overrides`)
          lastStatus = res.status
          return overrides
        }
        lastStatus = res.status
        const body: any = await res.json()
        return body?.overrides && typeof body.overrides === "object" ? body.overrides : {}
      } catch {
        return overrides // super-badger down: keep what we had
      }
    }

    const detect = async () => {
      const next = new Map<string, number | undefined>()
      await Promise.all(
        rows(await ctx.provider.list()).map(async (p: any) => {
          const baseURL = p?.settings?.baseURL
          if (typeof baseURL !== "string" || !shouldProbe(p, only)) return
          const apiKey = typeof p.settings.apiKey === "string" ? p.settings.apiKey : undefined
          next.set(p.id, await probeContext(baseURL, interval / 2, apiKey))
        }),
      )
      return next
    }

    await ctx.model.transform((editor: any) => {
      for (const m of editor.list()) {
        const detected = byProvider.get(m.providerID) ?? cachedContext(m.settings?.baseURL)
        const limit = effectiveLimit(detected, overrides[`${m.providerID}/${m.id}`], maxOutput)
        if (!limit) continue
        editor.update(m.providerID, m.id, (d: any) => {
          d.limit = { ...d.limit, ...limit }
        })
      }
    })

    // ---- tools ----

    let tools: ToolDef[] = []
    let toolsKey = "[]"

    // undefined: couldn't ask (keep what's registered).
    const loadTools = async (): Promise<ToolDef[] | undefined> => {
      if (!sbURL) return []
      try {
        const res = await fetch(`${sbURL}/internal/tools`, { signal: AbortSignal.timeout(PROBE_TIMEOUT_MS), headers: sbHeaders() })
        if (!res.ok) return undefined
        const body: any = await res.json()
        return Array.isArray(body?.tools) ? body.tools.filter(isToolDef) : []
      } catch {
        return undefined
      }
    }

    const callTool = async (name: string, input: unknown, call: any) => {
      const res = await fetch(`${sbURL}/internal/tools/${encodeURIComponent(name)}`, {
        method: "POST",
        headers: { "content-type": "application/json", ...sbHeaders() },
        body: JSON.stringify({ sessionID: call?.sessionID, input: input ?? {} }),
        signal: call?.signal,
      })
      const body: any = await res.json().catch(() => ({ error: `super-badger answered HTTP ${res.status}` }))
      if (!res.ok || body?.error) throw new Error(String(body?.error ?? `super-badger answered HTTP ${res.status}`))
      return { content: String(body?.content ?? ""), ...(body?.metadata ? { metadata: body.metadata } : {}) }
    }

    await ctx.tool.transform((editor: any) => {
      for (const t of tools) {
        if (editor.get?.(t.name)) continue // never shadow one of opencode's own
        editor.add({
          name: t.name,
          description: t.description,
          input: t.input,
          options: { codemode: false },
          execute: (input: unknown, call: any) => callTool(t.name, input, call),
        })
      }
    })

    const refreshTools = async () => {
      const next = await loadTools()
      if (!next) return
      const key = JSON.stringify(next)
      if (key === toolsKey) return
      tools = next
      toolsKey = key
      debug("tools changed", next.map((t) => t.name))
      await ctx.tool.reload()
    }

    // ---- image model ----

    let imageModel: ImageModel | null = null
    let imageKey = "null"

    // undefined: couldn't ask (keep what's registered).
    const loadImageModel = async (): Promise<ImageModel | null | undefined> => {
      if (!sbURL) return null
      try {
        const res = await fetch(`${sbURL}/internal/image-model`, { signal: AbortSignal.timeout(PROBE_TIMEOUT_MS), headers: sbHeaders() })
        if (!res.ok) return undefined
        const body: any = await res.json()
        const m = body?.model
        return m && typeof m.providerID === "string" && typeof m.modelID === "string" && typeof m.baseURL === "string" ? m : null
      } catch {
        return undefined
      }
    }

    await ctx.provider.transform((editor: any) => {
      const m = imageModel
      if (!m) return
      editor.update(m.providerID, (p: any) => {
        p.name = m.name
        p.package = m.package
        p.settings = { ...p.settings, baseURL: m.baseURL, apiKey: m.apiKey }
      })
      editor.models.update(m.providerID, m.modelID, (d: any) => {
        d.type = "image"
        d.name = m.name
        d.capabilities = { ...d.capabilities, input: ["text"], output: ["image"] }
      })
    })

    await ctx.model.transform((editor: any) => {
      const m = imageModel
      for (const d of editor.list()) {
        if (d.type !== "image") continue
        if (m && d.providerID === m.providerID && d.id === m.modelID) continue
        editor.remove(d.providerID, d.id)
      }
    })

    const refreshImageModel = async () => {
      const next = await loadImageModel()
      if (next === undefined) return
      const key = JSON.stringify(next)
      if (key === imageKey) return
      imageModel = next
      imageKey = key
      debug("image model changed", next && `${next.providerID}/${next.modelID}`)
      await ctx.provider.reload()
      await ctx.model.reload()
    }

    const refresh = async () => {
      await refreshTools().catch((e) => console.error("superbadger: tools refresh failed", e))
      await refreshImageModel().catch((e) => console.error("superbadger: image model refresh failed", e))
      const [detected, ov] = await Promise.all([detect(), loadOverrides()])
      const changed =
        JSON.stringify([...detected].sort()) !== JSON.stringify([...byProvider].sort()) ||
        JSON.stringify(ov) !== JSON.stringify(overrides)
      byProvider = detected
      overrides = ov
      if (!changed) return
      debug("limits changed", { detected: [...detected], overrides: ov })
      await ctx.model.reload()
    }
    const refreshLogged = () => void refresh().catch((e) => console.error("superbadger: limits refresh failed", e))
    let soon: ReturnType<typeof setTimeout> | undefined
    const scheduleRefresh = () => {
      if (soon) return
      soon = setTimeout(() => {
        soon = undefined
        refreshLogged()
      }, 250)
    }
    await refresh().catch((e) => console.error("superbadger: limits refresh failed", e))
    // Config-defined providers finish registering shortly after setup without
    // a provider event; catch them in the first seconds, not an interval later.
    const early = [500, 1_000, 2_000, 4_000].map((ms) => setTimeout(scheduleRefresh, ms))
    const timer = setInterval(refreshLogged, interval)

    // ---- background commands ----

    const subagent = new Map<string, boolean>() // session ID -> has a parent
    const isSubagent = async (sessionID: string) => {
      let is = subagent.get(sessionID)
      if (is === undefined) {
        const s: any = await ctx.session.get({ sessionID } as any)
        is = Boolean((s?.data ?? s)?.parentID)
        subagent.set(sessionID, is)
      }
      return is
    }
    const guide = async (event: any) => {
      try {
        if (!event.tools?.shell || (await isSubagent(event.sessionID))) return
        event.system.push({ type: "text", text: BACKGROUND_GUIDANCE })
      } catch (e) {
        console.error("superbadger: background guidance skipped", e)
      }
    }
    if (opts.backgroundGuidance !== false) {
      await ctx.session.hook("context", guide)
      // The same prompt as the turns before it, or the engine reads the whole transcript again.
      await ctx.session.hook("compaction", guide)
    }

    if (sbURL) {
      // A failing hook would fail the turn, so nothing here may throw.
      await ctx.session.hook("experimental.idle", async (event: any) => {
        try {
          await fetch(`${sbURL}/internal/idle`, {
            method: "POST",
            headers: { "content-type": "application/json", ...sbHeaders() },
            body: JSON.stringify({ sessionID: event.sessionID, background: idleJobs(event) }),
            signal: AbortSignal.timeout(PROBE_TIMEOUT_MS),
          })
        } catch (e) {
          debug("idle report failed", e)
        }
      })
    }

    // ---- compaction ----

    const failed = new Set<string>() // last compaction failed: the next one is written below
    const healing = new Set<string>() // a fallback compaction was requested since the last success
    const events = new AbortController()
    void (async () => {
      try {
        for await (const ev of (ctx.event as any).subscribe({
          types: ["session.compaction.failed", "session.compaction.ended", "provider.updated", "model.updated"],
          signal: events.signal,
        })) {
          if (ev?.type === "provider.updated" || ev?.type === "model.updated") {
            scheduleRefresh() // refresh() only reloads on a change, so its own reload doesn't loop
            continue
          }
          const sid = ev?.data?.sessionID
          if (!sid) continue
          if (ev.type === "session.compaction.ended") {
            failed.delete(sid)
            healing.delete(sid)
            continue
          }
          // compaction.failed: retry at once through the fallback, so the
          // session heals without waiting for the next prompt. A failure of
          // that retry is left to super-badger.
          failed.add(sid)
          if (healing.has(sid)) continue
          healing.add(sid)
          debug("compaction failed; compacting again via fallback", sid)
          ;(ctx.session as any).compact({ sessionID: sid }).catch((e: unknown) => console.error("superbadger: heal compact failed", e))
        }
      } catch (e) {
        if (!events.signal.aborted) console.error("superbadger: event subscription ended", e)
      }
    })()

    await (ctx.session as any).hook("compaction", async (event: any) => {
      if (!failed.has(event.sessionID)) return // opencode's own summary first
      const model = rows(await ctx.model.list()).find((m) => m.providerID === event.model.providerID && m.id === event.model.id)
      const window = Number(model?.limit?.context) || 32_768
      const output = Math.min(Number(model?.limit?.output) || 4_096, 4_096)
      const budget = Math.max(1_024, window - output - Math.ceil(SUMMARY_PROMPT.length / 3) - 1_024)
      const transcript = fitTranscript(flatten(event.messages), budget)
      let text: string
      try {
        const res: any = await (ctx as any).experimental.generate.text({
          model: { providerID: event.model.providerID, id: event.model.id },
          prompt: `${SUMMARY_PROMPT}\n\n<transcript>\n${transcript}\n</transcript>`,
        })
        text = String(res?.text ?? "")
      } catch (e) {
        // The model call itself failed: leave event.result unset. opencode
        // then makes its own summary request; if that fails too, super-badger
        // rolls the station over.
        console.error("superbadger: fallback summary failed", e)
        return
      }
      debug("fallback summary written", event.sessionID, text.length)
      event.result = { summary: ensureTemplate(text), metadata: { superbadger: "fallback-summary" } }
    })

    return () => {
      clearInterval(timer)
      early.forEach(clearTimeout)
      if (soon) clearTimeout(soon)
      events.abort()
    }
  },
})
