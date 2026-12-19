import {EventMsg, UsageInfo} from './chat';
import {settingsStore} from './settings';

export type StationStatus = 'idle' | 'active' | 'error';

// The fixed header buttons/badges that can be opted into the top bar (see
// StationSettingsScreen) — "data" isn't included since that's always shown,
// it's the only way to reach this config. "tokens" is a badge (a
// label:value pill, like a data point) rather than a button.
export type TopBarActionKey = 'compact' | 'kill' | 'reset' | 'delete' | 'tokens';

export interface Station {
  id: number;
  name: string;
  // Owner-settable tag metric sources can target instead of id/name (see
  // server/metrics's poller) — null until set.
  alias: string | null;
  // Hex string from STATION_COLORS (see stationColors.ts), carried into push
  // notifications as the accent color.
  color: string;
  // Owner opt-in list of which fixed header action buttons show on the top
  // bar — empty by default, matching every other top-bar element's "nothing
  // unless you opt in" rule.
  top_bar_actions: TopBarActionKey[];
  provider_id: string;
  model_id: string;
  directory: string;
  agent: string;
  opencode_session_id: string;
  status: StationStatus;
  // Live-checked on every fetch (see server's station.Service.Reachable) —
  // unlike status, this reflects whether the model is answering *right now*,
  // not whether a session was created at some point in the past.
  reachable: boolean;
  // Set from Settings → Stations: hidden stations stay configured but are
  // left off the home list, drawer and swipe rotation; `position` is the
  // owner's chosen order (the server already returns stations sorted by it).
  hidden: boolean;
  position: number;
  // Auto mode: when a reply outgrows the model's context window, the server
  // compacts the session and sends auto_continue_prompt (its own default
  // when empty) instead of stopping on the error.
  auto_mode: boolean;
  auto_continue_prompt: string;
  // The image decode model this station uses (see ImageDecoder); null
  // follows the default.
  image_decoder_id: number | null;
  created_at: string;
  updated_at: string;
}

export interface ModelLimit {
  context: number;
  output: number;
}

// What a model takes in and puts out ("text", "image", ...) — from
// opencode's own model capabilities (see server/api/limits.go's modelOut).
export interface ModelModalities {
  input?: string[];
  output?: string[];
}

export interface OpencodeProviderModel {
  id?: string;
  name?: string;
  // What opencode compacts against right now (see GET /limits for where
  // it comes from).
  limit?: ModelLimit;
  modalities?: ModelModalities;
}

export interface OpencodeProvider {
  id: string;
  name?: string;
  baseURL?: string;
  models: Record<string, OpencodeProviderModel>;
}

export interface OpencodeProvidersResponse {
  providers: OpencodeProvider[];
  default: Record<string, string>;
  // opencode has an image model, so every agent is offered its
  // image_generate tool (its images show up in the chat on their own).
  imageGeneration?: boolean;
  // opencode's image-generation models and where they're served — offered
  // to fill in the generate_image tool's endpoint.
  imageModels?: {provider_id: string; model_id: string; name: string; baseURL?: string}[];
}

// Whether a station's model takes images as input — what gates the
// composer's image picker. False when the model isn't listed (or an older
// server sends no modalities).
export function modelAcceptsImages(resp: OpencodeProvidersResponse, providerId: string, modelId: string): boolean {
  const model = resp.providers.find(p => p.id === providerId)?.models[modelId];
  return !!model?.modalities?.input?.includes('image');
}

// An image attached to a prompt: base64 data (no data: prefix) + its mime.
export interface PromptImage {
  data: string;
  mime: string;
  name?: string;
}

// Absolute URL for a server-relative media path (an image part's url, see
// server/opencode/media.go). An <Image> on the web can't send the
// Authorization header, so — like the WebSocket — the token rides along as
// a query param.
export function mediaURL(path: string): string {
  if (/^(https?|data):/.test(path)) return path;
  const {serverUrl, authToken} = settingsStore.get();
  const url = `${serverUrl}${path}`;
  return authToken ? `${url}${url.includes('?') ? '&' : '?'}token=${encodeURIComponent(authToken)}` : url;
}

// React Native's fetch on Android runs on OkHttp with every timeout set to 0
// (unlimited). A pooled keep-alive connection that died silently (network
// switch, VPN reconnect, NAT expiry) then swallows the request forever: no
// error, so the caller's spinner never clears and nothing retries. Aborting
// after a bound turns that into a normal failure and cancels the OkHttp call,
// which drops the dead connection so the next request dials a fresh one.
// Matches the TUI's 30s http.Client bound in spirit, shorter since a phone
// user is staring at a spinner.
const DEFAULT_TIMEOUT_MS = 15_000;

// The server holds a compact request open until opencode finishes
// summarizing, which can take minutes on a slow local model — same bound as
// the TUI's compactTimeout.
const COMPACT_TIMEOUT_MS = 15 * 60_000;

// A history page is only a few messages, but their tool outputs can add up
// to megabytes, and the bound includes reading the body: at 15s a slow
// cellular link would time out the same page on every retry, forever.
const HISTORY_TIMEOUT_MS = 60_000;

// Runs fn with an AbortSignal that fires after timeoutMs. The bound covers
// everything fn awaits, body read included: a connection can just as well
// die between the headers and the end of a large body (e.g. history pages).
export async function withTimeout<T>(
  label: string,
  timeoutMs: number,
  fn: (signal: AbortSignal) => Promise<T>,
): Promise<T> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fn(controller.signal);
  } catch (err) {
    if (controller.signal.aborted) {
      throw new Error(`${label}: timed out after ${timeoutMs / 1000}s`);
    }
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

const SERVER_URL_UNSET = 'No server URL set (Settings → Server URL)';

async function request<T>(path: string, init?: RequestInit, timeoutMs = DEFAULT_TIMEOUT_MS): Promise<T> {
  const {serverUrl, authToken} = settingsStore.get();
  // Fail fast instead of fetching a relative path against whatever origin
  // served the page (see settings.ts's DEFAULT_WEB_URL).
  if (!serverUrl) {
    throw new Error(SERVER_URL_UNSET);
  }
  const headers: Record<string, string> = {'Content-Type': 'application/json'};
  // The server has no auth yet — sent ahead of time so the header is already
  // wired up once it does; harmless no-op until then.
  if (authToken) {
    headers.Authorization = `Bearer ${authToken}`;
  }

  const label = `${init?.method ?? 'GET'} ${path}`;
  return withTimeout(label, timeoutMs, async signal => {
    const res = await fetch(`${serverUrl}${path}`, {
      headers,
      ...init,
      signal,
    });
    if (!res.ok) {
      const body = await res.text().catch(() => '');
      throw new Error(`${label}: ${res.status} ${body}`);
    }
    if (res.status === 204) {
      return undefined as T;
    }
    return (await res.json()) as T;
  });
}

export function listStations(): Promise<Station[]> {
  return request<Station[]>('/stations');
}

// Saves Settings → Stations in one call: `active` in display/rotation order,
// then `hidden` (still configured, just off the home list, drawer and swipe
// rotation). See server/database's UpdateStationLayout.
export function updateStationLayout(active: number[], hidden: number[]): Promise<void> {
  return request<void>('/stations/layout', {
    method: 'PUT',
    body: JSON.stringify({active, hidden}),
  });
}

// Checks superbadger itself, not opencode or any station's model — a plain
// fetch failure here (network error/refused connection) means "the server
// address in Settings is wrong or superbadger isn't running", distinct from
// a station being unreachable (that's a live model, not the server).
export async function checkServerHealth(): Promise<boolean> {
  try {
    // Under App.tsx's 10s poll interval, so a slow check can't land after
    // the next one and flip the banner back to a stale answer.
    await request('/health', undefined, 8_000);
    return true;
  } catch {
    return false;
  }
}

export function getStation(id: number): Promise<Station> {
  return request<Station>(`/stations/${id}`);
}

export function createStation(params: {
  name: string;
  provider_id: string;
  model_id: string;
  directory?: string;
}): Promise<Station> {
  return request<Station>('/stations', {
    method: 'POST',
    body: JSON.stringify(params),
  });
}

export function deleteStation(id: number): Promise<void> {
  return request<void>(`/stations/${id}`, {method: 'DELETE'});
}

export function updateStation(
  id: number,
  updates: {
    name?: string;
    alias?: string | null;
    color?: string;
    top_bar_actions?: TopBarActionKey[];
    auto_mode?: boolean;
    auto_continue_prompt?: string;
    // 0 goes back to the default decoder.
    image_decoder_id?: number;
  },
): Promise<Station> {
  return request<Station>(`/stations/${id}`, {
    method: 'PATCH',
    body: JSON.stringify(updates),
  });
}

export function resetStation(id: number): Promise<Station> {
  return request<Station>(`/stations/${id}/reset`, {method: 'POST'});
}

// Triggers opencode's conversation-summarization for a station's session —
// the same thing the CLI's /compact command does. Unlike reset, this keeps
// the session alive; it just folds older turns into a summary so context
// stays under the model's window.
export function compactStation(id: number): Promise<void> {
  return request<void>(`/stations/${id}/compact`, {method: 'POST'}, COMPACT_TIMEOUT_MS);
}

// Cancels a station's session's in-flight turn — the same thing the CLI's
// Escape/Ctrl-C does mid-response, for stopping a long-running or stuck
// reply without losing history the way Reset does.
export function abortStation(id: number): Promise<void> {
  return request<void>(`/stations/${id}/abort`, {method: 'POST'});
}

// The context gauge: tokens.ctx (what the context holds after the last
// step) against contextLimit. Same shape as the station WebSocket's live
// `usage` event, which keeps it current without polling.
export type StationUsage = UsageInfo & {type?: 'usage'; sessionID?: string};

export function getStationUsage(id: number): Promise<StationUsage> {
  return request<StationUsage>(`/stations/${id}/usage`);
}

// "7.1k / 12k" — the context gauge label. Without a known limit, just the
// used figure; null when there's nothing to show yet.
export function formatContextUsage(usage: UsageInfo | null | undefined): string | null {
  const ctx = usage?.tokens?.ctx ?? 0;
  const limit = usage?.contextLimit ?? 0;
  if (ctx <= 0) return null;
  return limit > 0 ? `${formatTokens(ctx)} / ${formatTokens(limit)}` : formatTokens(ctx);
}

// Context limits are per provider/model — shared by every station on that
// model — and applied by opencode live within ~10s (see server/api/limits.go).
export interface ModelLimitInfo {
  provider_id: string;
  model_id: string;
  name: string;
  // Effective: what opencode compacts against right now.
  context: number;
  output: number;
  // The engine's own n_ctx, 0 when it doesn't report one.
  detected: number;
  override: {context: number | null; output: number | null} | null;
  source: 'override' | 'detected' | 'default';
}

export function getLimits(providerId?: string, modelId?: string): Promise<ModelLimitInfo[]> {
  let q = '';
  if (providerId) {
    q = `?provider_id=${encodeURIComponent(providerId)}`;
    if (modelId) q += `&model_id=${encodeURIComponent(modelId)}`;
  }
  return request<ModelLimitInfo[]>(`/limits${q}`);
}

// Stores an override for a model; both null clears it.
export function setLimit(params: {
  provider_id: string;
  model_id: string;
  context: number | null;
  output: number | null;
}): Promise<void> {
  return request<void>('/limits', {method: 'PUT', body: JSON.stringify(params)});
}

// opencode's live run state for the station's session — "idle" whenever no
// reply is running (see server's stationRunStatus).
export function getStationRunStatus(id: number): Promise<{status: 'idle' | 'busy' | 'retry'}> {
  return request(`/stations/${id}/status`);
}

export function promptStation(id: number, text: string, files?: PromptImage[]): Promise<{events: EventMsg[]}> {
  return request<{events: EventMsg[]}>(`/stations/${id}/prompt`, {
    method: 'POST',
    body: JSON.stringify(files?.length ? {text, files} : {text}),
  });
}

// The history endpoint returns super-badger's own events (see
// server/opencode/translate.go's Event) — same shape as what streams over
// the station WebSocket, so both feed chat.ts's applyEvent/seedFromHistory.
// Paged by message, newest first: pass a page's `cursor` back as `before`
// to fetch the page older than it (see server/api/api.go stationHistory).
export interface HistoryPage {
  events: EventMsg[];
  cursor: string;
  hasMore: boolean;
}

export function getStationHistory(id: number, before?: string, limit = 5): Promise<HistoryPage> {
  // Built by hand, not with URLSearchParams: React Native's (Hermes on
  // Android) is only a partial stub — .set() throws "not implemented", which
  // crashed the app the first time it fetched an older page.
  let q = `limit=${limit}`;
  if (before) q += `&before=${encodeURIComponent(before)}`;
  return request<HistoryPage>(`/stations/${id}/history?${q}`, undefined, HISTORY_TIMEOUT_MS);
}

export function listProviders(): Promise<OpencodeProvidersResponse> {
  return request<OpencodeProvidersResponse>('/providers');
}

// An image decode model: a vision model that describes images for a station
// whose own model can't take them (see server/station/decode.go). The server
// sends it the images and passes its description to the station's model.
// One is the default; a station can bind its own.
export interface ImageDecoder {
  id: number;
  name: string;
  provider_id: string;
  model_id: string;
  // What the decoder is asked; empty uses the server's default prompt.
  prompt: string;
  // The decode request: the description's length cap, its temperature, and
  // how long to wait for it (the model may have to load first).
  max_tokens: number;
  temperature: number;
  timeout_seconds: number;
  is_default: boolean;
  // Off the home screen; still usable.
  hidden: boolean;
  position: number;
}

export interface DecodersResponse {
  decoders: ImageDecoder[];
  default_prompt: string;
}

export function listDecoders(): Promise<DecodersResponse> {
  return request<DecodersResponse>('/decoders');
}

export function createDecoder(params: {
  name: string;
  provider_id: string;
  model_id: string;
  prompt?: string;
}): Promise<ImageDecoder> {
  return request<ImageDecoder>('/decoders', {method: 'POST', body: JSON.stringify(params)});
}

export function updateDecoder(
  id: number,
  updates: {
    name?: string;
    prompt?: string;
    hidden?: boolean;
    max_tokens?: number;
    temperature?: number;
    timeout_seconds?: number;
  },
): Promise<ImageDecoder> {
  return request<ImageDecoder>(`/decoders/${id}`, {method: 'PATCH', body: JSON.stringify(updates)});
}

export function setDefaultDecoder(id: number): Promise<ImageDecoder> {
  return request<ImageDecoder>(`/decoders/${id}/default`, {method: 'POST'});
}

export function deleteDecoder(id: number): Promise<void> {
  return request<void>(`/decoders/${id}`, {method: 'DELETE'});
}

// An agent tool super-badger offers opencode's models (generate_image,
// show_image, decode_image, ...; see server/station/tools.go). The server
// describes each one's settings (fields), so the app renders them without
// knowing any tool.
export interface ToolField {
  key: string;
  label: string;
  hint?: string;
  placeholder?: string;
  kind: 'text' | 'url' | 'number' | 'secret' | 'multiline';
  required?: boolean;
  // Applies when the setting is empty.
  default?: string;
}

export interface AgentTool {
  name: string;
  title: string;
  about: string;
  default_description: string;
  enabled: boolean;
  fields: ToolField[];
  // Every setting but secrets (secrets_set says which of those are set).
  config: Record<string, string>;
  secrets_set: string[];
  // Enabled and ready; not_ready says what's missing.
  offered: boolean;
  not_ready?: string;
}

export function listTools(): Promise<{tools: AgentTool[]}> {
  return request<{tools: AgentTool[]}>('/tools');
}

// A secret left out of config keeps its stored value; clear removes it.
export function saveTool(
  name: string,
  body: {enabled: boolean; config: Record<string, string>; clear?: string[]},
): Promise<{tools: AgentTool[]}> {
  return request<{tools: AgentTool[]}>(`/tools/${name}`, {method: 'PUT', body: JSON.stringify(body)});
}

// The decoder a station uses: its own, else the default. null: none.
export function decoderFor(station: Station, decoders: ImageDecoder[]): ImageDecoder | null {
  return (
    decoders.find(d => d.id === station.image_decoder_id) ?? decoders.find(d => d.is_default) ?? null
  );
}

export function testProviderConnection(params: {
  base_url: string;
  api_key?: string;
}): Promise<{ok: boolean; error?: string}> {
  return request<{ok: boolean; error?: string}>('/providers/test', {
    method: 'POST',
    body: JSON.stringify(params),
  });
}

export interface MullvadOutput {
  output: string;
}

export function mullvadStatus(): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/status');
}

export function mullvadConnect(): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/connect', {method: 'POST'});
}

export function mullvadDisconnect(): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/disconnect', {method: 'POST'});
}

export function mullvadConfigure(accountToken: string): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/configure', {
    method: 'POST',
    body: JSON.stringify({account_token: accountToken}),
  });
}

export function mullvadSetLocation(params: {
  country: string;
  city?: string;
  hostname?: string;
}): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/location', {
    method: 'POST',
    body: JSON.stringify(params),
  });
}

export function mullvadListRelays(): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/relays');
}

export function mullvadSetLan(allow: boolean): Promise<MullvadOutput> {
  return request<MullvadOutput>('/mullvad/lan', {
    method: 'POST',
    body: JSON.stringify({allow}),
  });
}

// A Station's ad hoc data points (Super Galleon Station Standard API), one
// per external metric key (e.g. "gpu_temp_c", "tokens_per_sec"), populated
// by whatever MetricSource(s) the server is configured to poll.
export interface StationDataPoint {
  key: string;
  // Owner-supplied display name (e.g. "GPU Temp" for "gpu_temp_c") — empty
  // until set, in which case callers should fall back to `key`.
  label: string;
  value: number;
  // Decimal places to show when rendering `value` — a display preference
  // only, doesn't affect the value's stored precision.
  decimals: number;
  updated_at: string;
  show_on_top_bar: boolean;
  threshold_enabled: boolean;
  threshold_value: number;
  threshold_direction: 'above' | 'below';
  // Owner-controlled top-bar/list position (lower first) — see the "..."
  // config drawer's drag-to-reorder.
  order: number;
}

export function getStationDataPoints(id: number): Promise<StationDataPoint[]> {
  return request<StationDataPoint[]>(`/stations/${id}/datapoints`);
}

// "Temp deletes" a data point: hidden from the top bar and settings list
// until a fresh value arrives for it.
export function hideStationDataPoint(id: number, key: string): Promise<void> {
  return request<void>(`/stations/${id}/datapoints/${encodeURIComponent(key)}/hide`, {
    method: 'POST',
  });
}

// Persists the owner's drag-to-reorder result from the config drawer.
export function reorderStationDataPoints(id: number, order: string[]): Promise<void> {
  return request<void>(`/stations/${id}/datapoints/reorder`, {
    method: 'PUT',
    body: JSON.stringify({order}),
  });
}

// Renders a data point value at its owner-configured decimal precision (see
// StationDataPoint.decimals) — the one place this formatting happens, so the
// top-bar badges, the settings list, and the history chart all agree.
export function formatDataPointValue(value: number, decimals: number): string {
  return value.toFixed(Math.max(0, Math.min(6, decimals)));
}

// Shared with the station list's live token count badge (see StationCard) so
// both read the same "482k" style formatting.
export function formatTokens(n: number): string {
  // "12k", not "12.0k", for round figures like a context limit.
  return n >= 1000 ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : String(n);
}

export type HistoryRange = '1h' | '3h' | '12h' | '1d' | '2d' | '1w' | '1m' | '3m' | '1y' | 'max';

export interface HistoryBucket {
  ts: number; // unix seconds, bucket start
  value: number;
}

// Downsampled graph data for one data point — see server/api/history.go.
// Bucket width is sized server-side to the data actually present, capped at
// ~400 points regardless of range, so this is safe to render directly
// without any further client-side thinning.
export function getStationDataPointHistory(id: number, key: string, range: HistoryRange): Promise<HistoryBucket[]> {
  return request<HistoryBucket[]>(
    `/stations/${id}/datapoints/${encodeURIComponent(key)}/history?range=${range}`,
  );
}

export function updateStationDataPointSettings(
  id: number,
  key: string,
  settings: {
    label: string;
    decimals: number;
    show_on_top_bar: boolean;
    threshold_enabled: boolean;
    threshold_value: number;
    threshold_direction: 'above' | 'below';
  },
): Promise<void> {
  return request<void>(`/stations/${id}/datapoints/${encodeURIComponent(key)}/settings`, {
    method: 'PUT',
    body: JSON.stringify(settings),
  });
}

// MetricSource: one external Super Galleon Station Standard API endpoint the
// server polls on its own schedule — server-wide config, not per-station.
export interface MetricSource {
  id: number;
  name: string;
  url: string;
  api_key?: string | null;
  poll_interval_seconds: number;
  enabled: boolean;
}

export function listMetricSources(): Promise<MetricSource[]> {
  return request<MetricSource[]>('/metric-sources');
}

export function createMetricSource(params: {
  name: string;
  url: string;
  api_key?: string;
  poll_interval_seconds?: number;
  enabled?: boolean;
}): Promise<MetricSource> {
  return request<MetricSource>('/metric-sources', {
    method: 'POST',
    body: JSON.stringify(params),
  });
}

export function updateMetricSource(
  id: number,
  params: {
    name: string;
    url: string;
    api_key?: string;
    poll_interval_seconds?: number;
    enabled?: boolean;
  },
): Promise<void> {
  return request<void>(`/metric-sources/${id}`, {
    method: 'PUT',
    body: JSON.stringify(params),
  });
}

export function deleteMetricSource(id: number): Promise<void> {
  return request<void>(`/metric-sources/${id}`, {method: 'DELETE'});
}

// Commands come from each metric source's sibling commands endpoint (see
// docs/command-spec.md) and belong to the source as a whole, not to any
// station. They're actions, not measurements: the server POSTs to the
// command's URL and streams the response back, so a slow command (model
// toggles run up to ~60s) can report progress instead of looking like one
// opaque wait.
export interface CommandOption {
  value: string;
  label: string;
  active: boolean;
}

export interface Command {
  source_id: number;
  source_name: string;
  path: string;
  label: string;
  url: string;
  // Display hints from the spec: a section heading, the "current state"
  // marker, a confirmation prompt, and a picker's choices.
  group: string;
  active: boolean;
  confirm: string;
  options?: CommandOption[];
}

export function listCommands(): Promise<Command[]> {
  return request<Command[]>('/commands');
}

// The final outcome of a command run (the spec's closing NDJSON event, or
// the HTTP status when the endpoint doesn't send one).
export interface CommandResult {
  ok: boolean;
  message: string;
}

// runCommand asks the server to POST to the command's URL and follows the
// streamed response. Uses XMLHttpRequest, not fetch: React Native's fetch
// only hands over the body once it's complete, while XHR's onprogress sees
// each chunk as it lands — that's what lets a minutes-long command (double
// mode loading ~50 GB of experts) show live progress. Each NDJSON
// `{"log": ...}` line goes to onLog; a non-JSON line is passed through as a
// log line too. While a call is in flight the button stays disabled — a
// second tap would double-fire the underlying action.
export function runCommand(
  sourceId: number,
  path: string,
  option: string | undefined,
  onLog: (line: string) => void,
): Promise<CommandResult> {
  const {serverUrl, authToken} = settingsStore.get();
  if (!serverUrl) {
    return Promise.reject(new Error(SERVER_URL_UNSET));
  }
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    let consumed = 0;
    let final: CommandResult | null = null;
    let lastLine = '';

    const handleLine = (line: string) => {
      if (!line.trim()) {
        return;
      }
      lastLine = line;
      try {
        const ev = JSON.parse(line);
        if (ev && typeof ev.ok === 'boolean') {
          final = {ok: ev.ok, message: String(ev.message ?? '')};
          return;
        }
        if (ev && typeof ev.log === 'string') {
          onLog(ev.log);
          return;
        }
      } catch {
        // not JSON: shown as a plain log line below
      }
      onLog(line);
    };
    // Complete lines only; a partial trailing line waits for the next chunk
    // (or the end of the response, via flushAll).
    const drain = (flushAll: boolean) => {
      const text = xhr.responseText ?? '';
      const end = flushAll ? text.length : text.lastIndexOf('\n') + 1;
      if (end <= consumed) {
        return;
      }
      text.slice(consumed, end).split('\n').forEach(handleLine);
      consumed = end;
    };

    xhr.open('POST', `${serverUrl}/commands/invoke`);
    xhr.setRequestHeader('Content-Type', 'application/json');
    if (authToken) {
      xhr.setRequestHeader('Authorization', `Bearer ${authToken}`);
    }
    xhr.onprogress = () => drain(false);
    xhr.onload = () => {
      if (xhr.status < 200 || xhr.status >= 300) {
        // Errors come back as one JSON body ({"error": ...}) from either
        // the server or the endpoint, not as a stream.
        let message = xhr.responseText;
        try {
          const body = JSON.parse(xhr.responseText);
          message = body.error ?? body.message ?? message;
        } catch {}
        resolve({ok: false, message: message || `HTTP ${xhr.status}`});
        return;
      }
      drain(true);
      resolve(final ?? {ok: true, message: lastLine.startsWith('{') ? '' : lastLine});
    };
    xhr.onerror = () => reject(new Error('command request failed'));
    xhr.send(JSON.stringify({source_id: sourceId, path, option}));
  });
}
