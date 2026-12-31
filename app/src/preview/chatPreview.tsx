// Dev-only entry for chat-preview.html: the real StationDetailScreen against
// a fake server (fetch) and socket (WebSocket) that stream a reply at ?tps=
// tokens a second (default 100). ?theme=<name> picks the theme; ?demo sends
// a prompt on load. Anything typed into the composer gets a reply too.
import React from 'react';
import ReactDOM from 'react-dom/client';

import {StationDetailScreen} from '../screens/StationDetailScreen';
import {settingsStore} from '../settings';
import {ThemeName, ThemeProvider, THEMES} from '../theme';

const params = new URLSearchParams(window.location.search);
const themeName = (params.get('theme') as ThemeName) in THEMES ? (params.get('theme') as ThemeName) : 'dark';
const TPS = Number(params.get('tps')) || 100;
const SERVER = 'http://preview.invalid';

const LOREM = (
  'lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor incididunt ut labore et dolore ' +
  'magna aliqua enim ad minim veniam quis nostrud exercitation ullamco laboris nisi aliquip ex ea commodo consequat'
).split(' ');
let seed = 7;
const rnd = () => (seed = (seed * 1664525 + 1013904223) >>> 0) / 2 ** 32;
const words = (n: number) =>
  Array.from({length: n}, (_, i) => {
    const w = LOREM[Math.floor(rnd() * LOREM.length)];
    return i === 0 ? w[0].toUpperCase() + w.slice(1) : w;
  }).join(' ') + '.';
const para = (sentences: number) => Array.from({length: sentences}, () => words(8 + Math.floor(rnd() * 8))).join(' ');

const station = {
  id: 1,
  name: 'super-badger',
  alias: null,
  color: '#2f81f7',
  top_bar_actions: [],
  provider_id: 'home-nixllm-ip-b',
  model_id: 'qwen4-heretic',
  directory: '/home/llm/super-badger',
  agent: 'build',
  opencode_session_id: 'ses_preview',
  status: 'active',
  reachable: true,
  hidden: false,
  position: 0,
  image_decoder_id: null,
};

let n = 0;
const id = (p: string) => `${p}${++n}`;

// A finished exchange, as history.
function historyEvents() {
  const u = id('msg_u'),
    a = id('msg_a');
  return [
    {type: 'msg', messageID: u, role: 'user', done: true},
    {type: 'part', messageID: u, partID: id('p'), kind: 'text', text: 'why does the chat jump when it scrolls?'},
    {type: 'msg', messageID: a, role: 'assistant', done: true},
    {type: 'part', messageID: a, partID: id('p'), kind: 'reasoning', text: para(4)},
    {
      type: 'part',
      messageID: a,
      partID: id('p'),
      kind: 'tool',
      tool: 'read',
      status: 'completed',
      input: {filePath: 'app/src/screens/StationDetailScreen.tsx'},
      output: '2,301 lines',
    },
    {
      type: 'part',
      messageID: a,
      partID: id('p'),
      kind: 'text',
      text: `${para(2)}\n\n## What moves\n\n- ${words(9)}\n- ${words(11)} \`onContentSizeChange\` ${words(4)}\n- ${words(8)}\n\n${para(2)}`,
    },
  ];
}

const sockets = new Set<FakeSocket>();

class FakeSocket {
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((e: {data: string}) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(_url: string) {
    sockets.add(this);
    setTimeout(() => {
      this.readyState = 1;
      this.onopen?.();
      this.emit({type: 'status', status: 'idle'});
      this.emit({type: 'queue', items: []});
    }, 30);
  }
  emit(evt: object) {
    this.onmessage?.({data: JSON.stringify(evt)});
  }
  send(data: string) {
    const msg = JSON.parse(data);
    if (msg.type === 'prompt') reply(msg.text);
  }
  close() {
    this.readyState = 3;
    sockets.delete(this);
  }
}

function broadcast(evt: object) {
  sockets.forEach(s => s.emit(evt));
}

// Streams a reply: thinking, a tool call, then markdown text, a token (a
// word) at a time at TPS.
function reply(text: string) {
  const u = id('msg_u');
  broadcast({type: 'msg', messageID: u, role: 'user', done: true});
  broadcast({type: 'part', messageID: u, partID: id('p'), kind: 'text', text});
  broadcast({type: 'status', status: 'busy'});
  const a = id('msg_a');
  const steps: (() => number)[] = [];
  const stream = (kind: 'text' | 'reasoning', body: string) => {
    const pid = id('p');
    steps.push(() => (broadcast({type: 'part', messageID: a, partID: pid, kind, text: ''}), 0));
    for (const tok of body.split(/(?<=\s)/)) steps.push(() => (broadcast({type: 'part', messageID: a, partID: pid, kind, delta: tok}), 1));
  };
  steps.push(() => (broadcast({type: 'msg', messageID: a, role: 'assistant'}), 0));
  stream('reasoning', para(4));
  const tid = id('p');
  steps.push(() => (broadcast({type: 'part', messageID: a, partID: tid, kind: 'tool', tool: 'bash', status: 'running', input: {command: 'grep -rn onContentSizeChange src'}}), -1800));
  steps.push(() => (broadcast({type: 'part', messageID: a, partID: tid, kind: 'tool', tool: 'bash', status: 'completed', input: {command: 'grep -rn onContentSizeChange src'}, output: 'src/screens/StationDetailScreen.tsx:862'}), 0));
  const fid = id('p');
  steps.push(() => (broadcast({type: 'part', messageID: a, partID: fid, kind: 'tool', tool: 'bash', status: 'running', input: {command: 'npm run lint'}}), -1800));
  steps.push(() => (broadcast({type: 'part', messageID: a, partID: fid, kind: 'tool', tool: 'bash', status: 'error', input: {command: 'npm run lint'}, error: 'exit status 1'}), -700));
  stream('text', `${para(3)}\n\n## The fix\n\n- ${words(10)}\n- ${words(12)}\n- ${words(9)}\n\n\`\`\`tsx\n<FlatList\n  inverted\n  maintainVisibleContentPosition={{minIndexForVisible: 0}}\n/>\n\`\`\`\n\n${para(3)}`);
  steps.push(() => (broadcast({type: 'msg', messageID: a, role: 'assistant', done: true}), 0));
  steps.push(() => (broadcast({type: 'status', status: 'idle'}), 0));

  let i = 0;
  let budget = 0;
  let last = performance.now();
  const tick = () => {
    const now = performance.now();
    budget += ((now - last) * TPS) / 1000;
    last = now;
    while (i < steps.length) {
      if (budget < 1 && i > 0) break;
      const cost = steps[i]();
      i++;
      if (cost < 0) {
        // a tool running: pause
        budget = 0;
        setTimeout(tick, -cost);
        return;
      }
      budget -= cost;
    }
    if (i < steps.length) setTimeout(tick, 16);
  };
  setTimeout(tick, 200);
}

const routes: [RegExp, () => unknown][] = [
  [/\/stations\/1\/history/, () => ({events: historyEvents(), cursor: '', hasMore: false})],
  [/\/stations\/1\/status$/, () => ({status: 'idle'})],
  [/\/stations\/1\/usage$/, () => ({tokens: {ctx: 23000}, contextLimit: 131072})],
  [/\/stations\/1\/datapoints/, () => []],
  [/\/stations\/1$/, () => station],
  [/\/providers/, () => ({providers: []})],
  [/\/decoders/, () => ({decoders: []})],
];

const realFetch = window.fetch.bind(window);
window.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
  const url = String(input instanceof Request ? input.url : input);
  if (!url.startsWith(SERVER)) return realFetch(input, init);
  const path = url.slice(SERVER.length).split('?')[0];
  const hit = routes.find(([re]) => re.test(path));
  return new Response(JSON.stringify(hit ? hit[1]() : {}), {status: 200, headers: {'Content-Type': 'application/json'}});
}) as typeof fetch;
(window as unknown as {WebSocket: unknown}).WebSocket = FakeSocket;

settingsStore.save({...settingsStore.get(), serverUrl: SERVER, authToken: '', themeName}).finally(() => {
  ReactDOM.createRoot(document.getElementById('root')!).render(
    <ThemeProvider>
      <StationDetailScreen stationId={1} onNavigate={() => {}} onHeaderChange={() => {}} />
    </ThemeProvider>,
  );
  if (params.has('demo')) setTimeout(() => reply('ok and make the replies lighter, no bubbles'), 1200);
});
