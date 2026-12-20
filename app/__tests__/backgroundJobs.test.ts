import {applyEvent, emptyChatState, getTurn, BackgroundJob} from '../src/chat';
import {formatElapsed, jobKindTag, jobsSummary} from '../src/components/BackgroundJobs';
import {imageFileName} from '../src/imageDownload';

const job = (id: string, status: string, kind = 'shell'): BackgroundJob => ({
  id,
  kind,
  status,
  label: id,
  time: {started: 0},
});

describe('background tool parts', () => {
  it('carries the background flag onto the tool part', () => {
    let s = applyEvent(emptyChatState, {type: 'msg', messageID: 'm', role: 'assistant'});
    s = applyEvent(s, {
      type: 'part',
      messageID: 'm',
      partID: 'c1',
      kind: 'tool',
      tool: 'shell',
      status: 'completed',
      background: true,
    });
    s = applyEvent(s, {type: 'part', messageID: 'm', partID: 'c2', kind: 'tool', tool: 'read', status: 'completed'});
    const turn = getTurn(s, 'm')!;
    const c1 = turn.parts.c1;
    const c2 = turn.parts.c2;
    expect(c1.kind === 'tool' && c1.background).toBe(true);
    expect(c2.kind === 'tool' && c2.background).toBeFalsy();
  });
});

describe('jobs bar text', () => {
  it('summarizes running and finished jobs', () => {
    expect(jobsSummary([job('a', 'running')])).toBe('1 background job · 1 running');
    expect(jobsSummary([job('a', 'running'), job('b', 'completed'), job('c', 'error')])).toBe(
      '3 background jobs · 1 running, 2 finished',
    );
  });

  it('formats elapsed time', () => {
    expect(formatElapsed(8_400)).toBe('8s');
    expect(formatElapsed(245_000)).toBe('4m 05s');
    expect(formatElapsed(3_720_000)).toBe('1h 02m');
    expect(formatElapsed(-5)).toBe('0s');
  });

  it('tags kinds', () => {
    expect(jobKindTag('subagent')).toBe('agent');
    expect(jobKindTag('codemode')).toBe('script');
    expect(jobKindTag('')).toBe('job');
  });
});

describe('imageFileName', () => {
  const when = new Date(2026, 11, 20, 9, 5, 7);
  it('keeps a safe name and adds an extension', () => {
    expect(imageFileName('cat.png', 'image/png', when)).toBe('cat.png');
    expect(imageFileName('/home/x/out/sunset', 'image/jpeg', when)).toBe('sunset.jpg');
    expect(imageFileName('a<b>:c.webp', undefined, when)).toBe('a_b_c.webp');
  });
  it('makes one up when there is none', () => {
    expect(imageFileName(undefined, 'image/gif', when)).toBe('image-20261220-090507.gif');
    expect(imageFileName('..', undefined, when)).toBe('image-20261220-090507.png');
  });
});
