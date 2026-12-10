// What the live view knows about the gateway, and every figure it shows, worked out from the
// gateway's stream (D-023). Nothing here touches the page, so all of it is tested on its own.
// Like the gateway's log, the stream carries no request or answer text, and neither does this.

/** One finished request: the fields of its line in the gateway's log. */
export interface RequestRecord {
  id?: number;
  time: string;
  outcome: string;
  status: number;
  reason: string;
  path: string;
  client: string;
  role: string;
  backend: string;
  model: string;
  wait_ms: number;
  run_ms: number;
  prompt_tokens?: number;
  completion_tokens?: number;
}

/** A request waiting for a slot or running on one. */
export interface Live {
  id: number;
  client: string;
  role: string;
  pool: string;
  state: 'waiting' | 'running';
  since: string;
  wait_ms: number;
}

/** One model and its slots, with the roles that run on it. */
export interface PoolView {
  name: string;
  backend: string;
  model: string;
  slots: number;
  roles: string[];
}

/** One client as the manifest defines it. */
export interface ClientView {
  name: string;
  weight: number;
  roles: string[];
  waiting_limit: number;
}

export interface Snapshot {
  type: 'snapshot';
  now: string;
  started: string;
  build: string;
  as: 'viewer' | 'admin';
  paused: boolean;
  pools: PoolView[];
  clients: ClientView[];
  waiting_bytes: Record<string, number>;
  live: Live[];
  recent: RequestRecord[];
}

export interface Tick {
  type: 'tick';
  now: string;
  paused: boolean;
  waiting_bytes: Record<string, number>;
}

export type Message =
  | Snapshot
  | Tick
  | { type: 'wait' | 'run'; live: Live }
  | { type: 'done'; record: RequestRecord }
  | { type: 'paused'; paused: boolean };

/** How many finished requests the page keeps: as many as the gateway does. */
export const KEEP = 500;

/** Everything the page draws from. */
export interface State {
  started: number;
  build: string;
  as: 'viewer' | 'admin';
  paused: boolean;
  pools: PoolView[];
  clients: ClientView[];
  waiting: Record<string, number>;
  live: Map<number, Live>;
  recent: RequestRecord[];
  /** The gateway's clock less this browser's, so times the gateway gave compare with Date.now. */
  offset: number;
}

// --- Reading a message ---------------------------------------------------------------------
// The stream is the gateway's own, but its text is still read as data of unknown shape: a
// message that is not what it should be is skipped, never half used.

function isObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}
const isString = (v: unknown): v is string => typeof v === 'string';
const isNumber = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
function isStringArray(v: unknown): v is string[] {
  return Array.isArray(v) && v.every(isString);
}
function isCounts(v: unknown): v is Record<string, number> {
  return isObject(v) && Object.values(v).every(isNumber);
}

function readLive(v: unknown): Live | null {
  if (!isObject(v)) return null;
  const { id, client, role, pool, state, since, wait_ms } = v;
  if (!isNumber(id) || !isString(client) || !isString(role) || !isString(pool)) return null;
  if ((state !== 'waiting' && state !== 'running') || !isString(since) || !isNumber(wait_ms))
    return null;
  return { id, client, role, pool, state, since, wait_ms };
}

function readRecord(v: unknown): RequestRecord | null {
  if (!isObject(v)) return null;
  const strings = ['time', 'outcome', 'reason', 'path', 'client', 'role', 'backend', 'model'];
  const numbers = ['status', 'wait_ms', 'run_ms'];
  if (!strings.every((k) => isString(v[k])) || !numbers.every((k) => isNumber(v[k]))) return null;
  const r: RequestRecord = {
    time: v['time'] as string,
    outcome: v['outcome'] as string,
    status: v['status'] as number,
    reason: v['reason'] as string,
    path: v['path'] as string,
    client: v['client'] as string,
    role: v['role'] as string,
    backend: v['backend'] as string,
    model: v['model'] as string,
    wait_ms: v['wait_ms'] as number,
    run_ms: v['run_ms'] as number,
  };
  // Optional fields are kept only when they are what they should be.
  if (isNumber(v['id'])) r.id = v['id'];
  if (isNumber(v['prompt_tokens'])) r.prompt_tokens = v['prompt_tokens'];
  if (isNumber(v['completion_tokens'])) r.completion_tokens = v['completion_tokens'];
  return r;
}

function readPool(v: unknown): PoolView | null {
  if (!isObject(v)) return null;
  const { name, backend, model, slots, roles } = v;
  if (!isString(name) || !isString(backend) || !isString(model) || !isNumber(slots)) return null;
  // A model no role runs on has no roles; the gateway sends an empty list, and null is read so too.
  if (roles !== null && !isStringArray(roles)) return null;
  return { name, backend, model, slots, roles: roles ?? [] };
}

function readClient(v: unknown): ClientView | null {
  if (!isObject(v)) return null;
  const { name, weight, roles, waiting_limit } = v;
  if (!isString(name) || !isNumber(weight) || !isStringArray(roles) || !isNumber(waiting_limit))
    return null;
  return { name, weight, roles, waiting_limit };
}

/** Every item of a list read with read, or null if the list or any item is not what it should be. */
function readAll<T>(v: unknown, read: (x: unknown) => T | null): T[] | null {
  if (v === null) return [];
  if (!Array.isArray(v)) return null;
  const out: T[] = [];
  for (const x of v) {
    const r = read(x);
    if (r === null) return null;
    out.push(r);
  }
  return out;
}

/** Reads one message of the stream, or returns null for one that is not what it should be. */
export function parseMessage(data: string): Message | null {
  let v: unknown;
  try {
    v = JSON.parse(data);
  } catch {
    return null;
  }
  if (!isObject(v)) return null;
  switch (v['type']) {
    case 'snapshot': {
      const pools = readAll(v['pools'], readPool);
      const clients = readAll(v['clients'], readClient);
      const live = readAll(v['live'], readLive);
      const recent = readAll(v['recent'], readRecord);
      const { now, started, build, as, paused, waiting_bytes } = v;
      if (!pools || !clients || !live || !recent) return null;
      if (!isString(now) || !isString(started) || !isString(build)) return null;
      if ((as !== 'viewer' && as !== 'admin') || typeof paused !== 'boolean') return null;
      if (!isCounts(waiting_bytes)) return null;
      return {
        type: 'snapshot',
        now,
        started,
        build,
        as,
        paused,
        pools,
        clients,
        waiting_bytes,
        live,
        recent,
      };
    }
    case 'tick': {
      const { now, paused, waiting_bytes } = v;
      if (!isString(now) || typeof paused !== 'boolean' || !isCounts(waiting_bytes)) return null;
      return { type: 'tick', now, paused, waiting_bytes };
    }
    case 'wait':
    case 'run': {
      const live = readLive(v['live']);
      return live ? { type: v['type'], live } : null;
    }
    case 'done': {
      const record = readRecord(v['record']);
      return record ? { type: 'done', record } : null;
    }
    case 'paused':
      return typeof v['paused'] === 'boolean' ? { type: 'paused', paused: v['paused'] } : null;
    default:
      return null;
  }
}

// --- Keeping the state ---------------------------------------------------------------------

/** The state a snapshot describes, with the clocks compared at the moment it arrived. */
export function fromSnapshot(s: Snapshot, localNow: number): State {
  return {
    started: Date.parse(s.started),
    build: s.build,
    as: s.as,
    paused: s.paused,
    pools: s.pools,
    clients: s.clients,
    waiting: s.waiting_bytes,
    live: new Map(s.live.map((l) => [l.id, l])),
    recent: s.recent.slice(-KEEP),
    offset: Date.parse(s.now) - localNow,
  };
}

/** Changes the state by one message that followed the snapshot. */
export function apply(st: State, m: Exclude<Message, Snapshot>, localNow: number): void {
  switch (m.type) {
    case 'tick':
      st.paused = m.paused;
      st.waiting = m.waiting_bytes;
      st.offset = Date.parse(m.now) - localNow;
      break;
    case 'wait':
    case 'run':
      st.live.set(m.live.id, m.live);
      break;
    case 'done':
      if (m.record.id !== undefined) st.live.delete(m.record.id);
      st.recent.push(m.record);
      if (st.recent.length > KEEP) st.recent.splice(0, st.recent.length - KEEP);
      break;
    case 'paused':
      st.paused = m.paused;
      break;
  }
}

// --- Figures -------------------------------------------------------------------------------

/** The middle value, or 0 for none. */
export function median(xs: number[]): number {
  return quantile(xs, 0.5);
}

/** The value at fraction q of the way through the sorted values (nearest rank), or 0 for none. */
export function quantile(xs: number[], q: number): number {
  if (xs.length === 0) return 0;
  const s = [...xs].sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.max(0, Math.ceil(q * s.length) - 1))] ?? 0;
}

/** Whether the gateway answered the request itself rather than passing it on: a refusal. */
export function refused(r: RequestRecord): boolean {
  return r.outcome === 'refused' || r.outcome === 'stopped_waiting';
}

/** The requests that finished within the last span of milliseconds. */
export function within(recent: RequestRecord[], now: number, span: number): RequestRecord[] {
  return recent.filter((r) => now - Date.parse(r.time) <= span);
}

export interface Minute {
  answered: number;
  refused: number;
  tokens: number;
  waitMedian: number;
  wait95: number;
  runMedian: number;
  run95: number;
}

/** The figures for the last minute: what was answered, refused, and how long it took. */
export function lastMinute(recent: RequestRecord[], now: number): Minute {
  const rs = within(recent, now, 60_000);
  const served = rs.filter((r) => r.outcome === 'served');
  const waits = served.map((r) => r.wait_ms);
  const runs = served.map((r) => r.run_ms);
  return {
    answered: served.length,
    refused: rs.filter(refused).length,
    tokens: served.reduce((a, r) => a + (r.prompt_tokens ?? 0) + (r.completion_tokens ?? 0), 0),
    waitMedian: median(waits),
    wait95: quantile(waits, 0.95),
    runMedian: median(runs),
    run95: quantile(runs, 0.95),
  };
}

export interface Share {
  client: string;
  /** The client's part of the slot time used in the window, from 0 to 1. */
  used: number;
  /** The part its weight entitles it to among the clients that used or wanted slots. */
  due: number;
}

/**
 * Each client's share of the slot time used in the last span of milliseconds, against its due by
 * weight. Running requests count for the time they have run so far. A client that neither used
 * nor wanted a slot in the window is owed nothing, as the gateway owes it nothing (D-003), so
 * its weight is left out of the others' due.
 */
export function shares(st: State, now: number, span: number): Share[] {
  const used = new Map<string, number>();
  const add = (c: string, ms: number) => used.set(c, (used.get(c) ?? 0) + ms);
  for (const r of st.recent) {
    if (r.run_ms <= 0) continue;
    const end = Date.parse(r.time);
    // Only the part of its run inside the window counts.
    const start = Math.max(end - r.run_ms, now - span);
    if (end > start) add(r.client, end - start);
  }
  const wanting = new Set<string>();
  for (const l of st.live.values()) {
    wanting.add(l.client);
    if (l.state === 'running')
      add(l.client, Math.max(0, now - Math.max(Date.parse(l.since), now - span)));
  }
  const total = [...used.values()].reduce((a, b) => a + b, 0);
  const active = st.clients.filter((c) => (used.get(c.name) ?? 0) > 0 || wanting.has(c.name));
  const weightOf = (cs: ClientView[]) => cs.reduce((a, c) => a + c.weight, 0);
  const activeWeight = weightOf(active);
  return st.clients.map((c) => ({
    client: c.name,
    used: total > 0 ? (used.get(c.name) ?? 0) / total : 0,
    due:
      activeWeight > 0
        ? active.includes(c)
          ? c.weight / activeWeight
          : 0
        : c.weight / weightOf(st.clients),
  }));
}

/** The number of requests answered in each 5-second window of the last 3 minutes, oldest first. */
export function answersPerWindow(recent: RequestRecord[], now: number): number[] {
  const windows = 36;
  const out = new Array<number>(windows).fill(0);
  for (const r of recent) {
    if (r.outcome !== 'served') continue;
    const age = now - Date.parse(r.time);
    const i = windows - 1 - Math.floor(age / 5000);
    if (age >= 0 && i >= 0) out[i] = (out[i] ?? 0) + 1;
  }
  return out;
}

export interface Timing {
  role: string;
  wait: number;
  run: number;
  count: number;
}

/** The median wait and run of each role's requests answered in the last 5 minutes. */
export function timingsByRole(st: State, now: number): Timing[] {
  const rs = within(st.recent, now, 300_000).filter((r) => r.outcome === 'served');
  const roles = st.pools.flatMap((p) => p.roles);
  return roles.map((role) => {
    const mine = rs.filter((r) => r.role === role);
    return {
      role,
      wait: median(mine.map((r) => r.wait_ms)),
      run: median(mine.map((r) => r.run_ms)),
      count: mine.length,
    };
  });
}

/** When each client was last seen: its latest finished request or the start of a live one. */
export function lastSeen(st: State): Map<string, number> {
  const seen = new Map<string, number>();
  const note = (c: string, t: number) => {
    if (c !== '' && t > (seen.get(c) ?? 0)) seen.set(c, t);
  };
  for (const r of st.recent) note(r.client, Date.parse(r.time));
  for (const l of st.live.values()) note(l.client, Date.parse(l.since));
  return seen;
}

export interface Slot {
  client: string;
  role: string;
  /** How long the request has run, in milliseconds. */
  elapsed: number;
  /** Its run so far against its role's median run, from 0 to 1: a guide, since no run's end is known. */
  progress: number;
}

/**
 * Each slot of a pool: the requests running on it, longest-running first, then empty slots. A
 * pool can briefly show more running than it has slots, between a slot's release and the done
 * event; those are shown, so nothing running is hidden.
 */
export function slotsOf(
  st: State,
  pool: PoolView,
  now: number,
  medians: Map<string, number>
): (Slot | null)[] {
  const running = [...st.live.values()]
    .filter((l) => l.pool === pool.name && l.state === 'running')
    .sort((a, b) => Date.parse(a.since) - Date.parse(b.since));
  const out: (Slot | null)[] = running.map((l) => {
    const elapsed = Math.max(0, now - Date.parse(l.since));
    const typical = medians.get(l.role) ?? 0;
    return {
      client: l.client,
      role: l.role,
      elapsed,
      progress: typical > 0 ? Math.min(1, elapsed / typical) : 0,
    };
  });
  while (out.length < pool.slots) out.push(null);
  return out;
}

/** How many requests wait for each pool. */
export function waitingFor(st: State, pool: string): number {
  let n = 0;
  for (const l of st.live.values()) if (l.pool === pool && l.state === 'waiting') n++;
  return n;
}

/** A duration as people read it: 850 ms, 4.2 s, 3 m 05 s. */
export function duration(ms: number): string {
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`;
  const s = Math.round(ms / 1000);
  return `${Math.floor(s / 60)} m ${String(s % 60).padStart(2, '0')} s`;
}

/** A count of bytes as people read it. */
export function bytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1 << 20) return `${(n / 1024).toFixed(0)} KB`;
  return `${(n / (1 << 20)).toFixed(n < 10 << 20 ? 1 : 0)} MB`;
}
