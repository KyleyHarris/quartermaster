import { describe, expect, it } from 'vitest';
import {
  answersPerWindow,
  apply,
  bytes,
  duration,
  fromSnapshot,
  KEEP,
  lastMinute,
  lastSeen,
  median,
  parseMessage,
  quantile,
  shares,
  slotsOf,
  timingsByRole,
  type Live,
  type RequestRecord,
  type Snapshot,
  type State,
} from './model';

const T0 = Date.parse('2026-01-01T12:00:00Z');
const at = (ms: number) => new Date(T0 + ms).toISOString();

function record(over: Partial<RequestRecord> = {}): RequestRecord {
  return {
    time: at(0),
    outcome: 'served',
    status: 200,
    reason: '',
    path: '/v1/chat/completions',
    client: 'app-a',
    role: 'general',
    backend: 'local',
    model: 'big-model',
    wait_ms: 0,
    run_ms: 1000,
    ...over,
  };
}

function live(over: Partial<Live> = {}): Live {
  return {
    id: 1,
    client: 'app-a',
    role: 'general',
    pool: 'big',
    state: 'running',
    since: at(0),
    wait_ms: 0,
    ...over,
  };
}

function snapshot(over: Partial<Snapshot> = {}): Snapshot {
  return {
    type: 'snapshot',
    now: at(0),
    started: at(-3_600_000),
    build: 'b1',
    as: 'viewer',
    paused: false,
    pools: [
      { name: 'big', backend: 'local', model: 'big-model', slots: 2, roles: ['general'] },
      { name: 'small', backend: 'local', model: 'small-model', slots: 1, roles: ['fast'] },
    ],
    clients: [
      { name: 'app-a', weight: 2, roles: ['general'], waiting_limit: 1 << 20 },
      { name: 'app-b', weight: 1, roles: ['general', 'fast'], waiting_limit: 1 << 20 },
      { name: 'app-c', weight: 1, roles: ['fast'], waiting_limit: 1 << 20 },
    ],
    waiting_bytes: {},
    live: [],
    recent: [],
    ...over,
  };
}

const state = (over: Partial<Snapshot> = {}): State => fromSnapshot(snapshot(over), T0);

describe('parseMessage', () => {
  it('reads each kind of message the gateway sends', () => {
    expect(parseMessage(JSON.stringify(snapshot()))?.type).toBe('snapshot');
    expect(
      parseMessage('{"type":"tick","now":"x","paused":true,"waiting_bytes":{"app-a":5}}')
    ).toEqual({
      type: 'tick',
      now: 'x',
      paused: true,
      waiting_bytes: { 'app-a': 5 },
    });
    expect(
      parseMessage(JSON.stringify({ type: 'wait', live: live({ state: 'waiting' }) }))?.type
    ).toBe('wait');
    expect(
      parseMessage(JSON.stringify({ type: 'done', record: record({ id: 4, prompt_tokens: 3 }) }))
    ).toEqual({
      type: 'done',
      record: record({ id: 4, prompt_tokens: 3 }),
    });
    expect(parseMessage('{"type":"paused","paused":false}')).toEqual({
      type: 'paused',
      paused: false,
    });
  });

  // A message of the wrong shape is skipped whole: a half-read one would draw wrong numbers.
  it('refuses a message that is not what it should be', () => {
    for (const bad of [
      'not json',
      '[]',
      'null',
      '{"type":"unknown"}',
      '{"type":"paused","paused":"yes"}',
      '{"type":"tick","now":"x","paused":true,"waiting_bytes":{"a":"5"}}',
      JSON.stringify({ type: 'wait', live: { ...live(), state: 'sleeping' } }),
      JSON.stringify({ type: 'done', record: { ...record(), status: '200' } }),
      JSON.stringify({ ...snapshot(), as: 'client' }),
      JSON.stringify({ ...snapshot(), pools: [{ name: 'x' }] }),
      JSON.stringify({ ...snapshot(), recent: [record(), { time: 1 }] }),
    ]) {
      expect(parseMessage(bad), bad).toBeNull();
    }
  });

  it('reads a null list as empty', () => {
    const s = parseMessage(
      JSON.stringify({
        ...snapshot(),
        recent: null,
        pools: [{ ...snapshot().pools[0], roles: null }],
      })
    );
    expect(s?.type === 'snapshot' && s.recent).toEqual([]);
    expect(s?.type === 'snapshot' && s.pools[0]?.roles).toEqual([]);
  });

  // Optional fields of the wrong type are dropped, not passed on as if they were numbers.
  it('drops optional fields of the wrong type', () => {
    const m = parseMessage(
      JSON.stringify({ type: 'done', record: { ...record(), prompt_tokens: 'many', id: 'x' } })
    );
    expect(m?.type === 'done' && m.record.prompt_tokens).toBeUndefined();
    expect(m?.type === 'done' && m.record.id).toBeUndefined();
  });
});

describe('fromSnapshot and apply', () => {
  it('follows a request from waiting to running to done', () => {
    const st = state();
    apply(st, { type: 'wait', live: live({ id: 7, state: 'waiting' }) }, T0);
    expect(st.live.get(7)?.state).toBe('waiting');
    apply(st, { type: 'run', live: live({ id: 7 }) }, T0);
    expect(st.live.get(7)?.state).toBe('running');
    apply(st, { type: 'done', record: record({ id: 7 }) }, T0);
    expect(st.live.has(7)).toBe(false);
    expect(st.recent.map((r) => r.id)).toEqual([7]);
  });

  // A refused request never waited, so it has no id and must leave the live ones alone.
  it('keeps live requests when a request with no id finishes', () => {
    const st = state({ live: [live({ id: 1 })] });
    apply(st, { type: 'done', record: record({ outcome: 'refused', status: 401 }) }, T0);
    expect(st.live.size).toBe(1);
  });

  it('keeps only the last KEEP finished requests', () => {
    const st = state();
    for (let i = 1; i <= KEEP + 5; i++) apply(st, { type: 'done', record: record({ id: i }) }, T0);
    expect(st.recent.length).toBe(KEEP);
    expect(st.recent[0]?.id).toBe(6);
  });

  // Times from the gateway are on its clock; the page compares them with its own, so the
  // difference is kept and renewed with each tick.
  it('keeps the difference between the clocks', () => {
    const st = fromSnapshot(snapshot({ now: at(5000) }), T0);
    expect(st.offset).toBe(5000);
    apply(
      st,
      { type: 'tick', now: at(1000), paused: true, waiting_bytes: { 'app-a': 9 } },
      T0 + 2000
    );
    expect(st.offset).toBe(-1000);
    expect(st.paused).toBe(true);
    expect(st.waiting).toEqual({ 'app-a': 9 });
  });

  it('turns the pause switch', () => {
    const st = state();
    apply(st, { type: 'paused', paused: true }, T0);
    expect(st.paused).toBe(true);
  });
});

describe('figures', () => {
  it('median and quantile by nearest rank, 0 for nothing', () => {
    expect(median([])).toBe(0);
    expect(median([5])).toBe(5);
    expect(median([3, 1, 2])).toBe(2);
    expect(quantile([1, 2, 3, 4, 5, 6, 7, 8, 9, 10], 0.95)).toBe(10);
    expect(quantile([1, 2, 3, 4, 5, 6, 7, 8, 9, 10], 0.5)).toBe(5);
  });

  // Only the last minute counts, refusals are counted apart, and tokens add both kinds.
  it('lastMinute counts what finished in the last minute', () => {
    const recent = [
      record({ time: at(-61_000), run_ms: 99_000 }),
      record({
        time: at(-30_000),
        wait_ms: 100,
        run_ms: 2000,
        prompt_tokens: 10,
        completion_tokens: 5,
      }),
      record({ time: at(-10_000), wait_ms: 300, run_ms: 4000 }),
      record({ time: at(-5_000), outcome: 'refused', status: 429, reason: 'queue_full' }),
      record({ time: at(-4_000), outcome: 'stopped_waiting', status: 503, reason: 'stopping' }),
    ];
    expect(lastMinute(recent, T0)).toEqual({
      answered: 2,
      refused: 2,
      tokens: 15,
      waitMedian: 100,
      wait95: 300,
      runMedian: 2000,
      run95: 4000,
    });
  });

  // Weighted shares as the gateway keeps them: an idle client is owed nothing, so its weight is
  // left out of the others' due.
  it('shares count slot time in the window against the due of the active clients', () => {
    const st = state({
      recent: [
        record({ client: 'app-a', time: at(-1000), run_ms: 3000 }),
        record({ client: 'app-b', time: at(-1000), run_ms: 1000 }),
        // Ran before the window: none of it counts.
        record({ client: 'app-c', time: at(-400_000), run_ms: 10_000 }),
      ],
    });
    const got = Object.fromEntries(shares(st, T0, 300_000).map((s) => [s.client, s]));
    expect(got['app-a']).toEqual({ client: 'app-a', used: 0.75, due: 2 / 3 });
    expect(got['app-b']).toEqual({ client: 'app-b', used: 0.25, due: 1 / 3 });
    expect(got['app-c']).toEqual({ client: 'app-c', used: 0, due: 0 });
  });

  it('shares count a running request for the time it has run, and a waiting client is due its weight', () => {
    const st = state({
      live: [
        live({ client: 'app-a', since: at(-2000) }),
        live({ id: 2, client: 'app-c', state: 'waiting', since: at(-500) }),
      ],
    });
    const got = Object.fromEntries(shares(st, T0, 300_000).map((s) => [s.client, s]));
    expect(got['app-a']?.used).toBe(1);
    expect(got['app-a']?.due).toBeCloseTo(2 / 3);
    expect(got['app-c']?.due).toBeCloseTo(1 / 3);
  });

  it('shares fall back to the weights when nothing ran', () => {
    expect(shares(state(), T0, 300_000).map((s) => s.due)).toEqual([0.5, 0.25, 0.25]);
  });

  it('answersPerWindow counts served requests into 5-second windows, newest last', () => {
    const w = answersPerWindow(
      [
        record({ time: at(-1000) }),
        record({ time: at(-2000) }),
        record({ time: at(-6000) }),
        record({ time: at(-200_000) }),
        record({ time: at(-1000), outcome: 'refused', status: 401 }),
      ],
      T0
    );
    expect(w.length).toBe(36);
    expect(w[35]).toBe(2);
    expect(w[34]).toBe(1);
    expect(w.reduce((a, b) => a + b, 0)).toBe(3);
  });

  it('timingsByRole gives each role its medians over the last 5 minutes', () => {
    const st = state({
      recent: [
        record({ role: 'general', time: at(-1000), wait_ms: 10, run_ms: 100 }),
        record({ role: 'general', time: at(-1000), wait_ms: 30, run_ms: 300 }),
        record({ role: 'general', time: at(-1000), wait_ms: 20, run_ms: 200 }),
        record({ role: 'general', time: at(-400_000), wait_ms: 9999, run_ms: 9999 }),
      ],
    });
    expect(timingsByRole(st, T0)).toEqual([
      { role: 'general', wait: 20, run: 200, count: 3 },
      { role: 'fast', wait: 0, run: 0, count: 0 },
    ]);
  });

  it('lastSeen takes the latest finished or live request of each client', () => {
    const st = state({
      recent: [
        record({ client: 'app-a', time: at(-9000) }),
        record({ client: '', time: at(0), outcome: 'refused' }),
      ],
      live: [live({ client: 'app-a', since: at(-1000) })],
    });
    const seen = lastSeen(st);
    expect(seen.get('app-a')).toBe(T0 - 1000);
    // A refusal with no client is no client's.
    expect(seen.has('')).toBe(false);
  });

  it('slotsOf fills each slot with a running request, longest first, then empty slots', () => {
    const st = state({
      live: [
        live({ id: 1, client: 'app-b', since: at(-1000) }),
        live({ id: 2, client: 'app-a', since: at(-3000) }),
        live({ id: 3, client: 'app-c', state: 'waiting' }),
        live({ id: 4, client: 'app-c', pool: 'small' }),
      ],
    });
    const big = st.pools[0];
    if (!big) throw new Error('no pool');
    const slots = slotsOf(st, big, T0, new Map([['general', 2000]]));
    expect(slots).toEqual([
      { client: 'app-a', role: 'general', elapsed: 3000, progress: 1 },
      { client: 'app-b', role: 'general', elapsed: 1000, progress: 0.5 },
    ]);
    const small = st.pools[1];
    if (!small) throw new Error('no pool');
    expect(slotsOf(state(), small, T0, new Map())).toEqual([null]);
  });

  it('duration and bytes read as people read them', () => {
    expect(duration(850)).toBe('850 ms');
    expect(duration(4210)).toBe('4.2 s');
    expect(duration(185_000)).toBe('3 m 05 s');
    expect(bytes(512)).toBe('512 B');
    expect(bytes(2048)).toBe('2 KB');
    expect(bytes(1.5 * (1 << 20))).toBe('1.5 MB');
    expect(bytes(256 * (1 << 20))).toBe('256 MB');
  });
});
