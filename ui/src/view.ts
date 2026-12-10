// Draws the live view. The layout is built once for each snapshot, since it follows the
// manifest's models and clients, and its numbers, bars and log are updated in place four times a
// second. Every name shown comes from the gateway and is set as text, never as markup.

import {
  answersPerWindow,
  bytes,
  duration,
  lastMinute,
  lastSeen,
  refused,
  shares,
  slotsOf,
  timingsByRole,
  waitingFor,
  type RequestRecord,
  type State,
} from './model';

/** Client colours, given in manifest order. They differ in lightness as well as hue. */
const COLOURS = ['#F2B84B', '#4CC3D9', '#B79CFF', '#7EE0A6', '#FF9C8F', '#F7A6D8'];
const SVG = 'http://www.w3.org/2000/svg';
/** How many log rows are shown. */
const LOG_ROWS = 50;

type Attrs = Record<string, string>;

/** Makes an element with a class, attributes and text or children. */
function el(tag: string, cls = '', attrs: Attrs = {}, kids: (Node | string)[] = []): HTMLElement {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  for (const k of kids) e.append(k);
  return e;
}

function svg(tag: string, attrs: Attrs = {}): SVGElement {
  const e = document.createElementNS(SVG, tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
  return e;
}

/** Sets text only when it changed, so the page is not redrawn four times a second for nothing. */
function text(e: Element, t: string): void {
  if (e.textContent !== t) e.textContent = t;
}

/** Sets a width as a percentage through the style object, which the page's policy allows. */
function width(e: HTMLElement, fraction: number): void {
  e.style.setProperty('width', `${Math.round(Math.max(0, Math.min(1, fraction)) * 1000) / 10}%`);
}

interface ClientCard {
  seen: HTMLElement;
  share: HTMLElement;
  due: HTMLElement;
  shareBar: HTMLElement;
  dueMark: HTMLElement;
  waiting: HTMLElement;
  held: HTMLElement;
  heldBar: HTMLElement;
}

interface SlotBox {
  box: HTMLElement;
  client: HTMLElement;
  elapsed: HTMLElement;
  bar: HTMLElement;
}

interface PoolCard {
  busy: HTMLElement;
  waiting: HTMLElement;
  slots: SlotBox[];
  grid: HTMLElement;
}

export interface Actions {
  pause(paused: boolean): void;
  signOut(): void;
}

/** The live view, drawn into a container element. */
export class View {
  private readonly root: HTMLElement;
  private readonly actions: Actions;
  private colour = new Map<string, string>();
  private clientCards = new Map<string, ClientCard>();
  private poolCards = new Map<string, PoolCard>();
  private flows: { client: string; pool: string; path: SVGElement }[] = [];
  private kpis = new Map<string, { value: HTMLElement; sub: HTMLElement }>();
  private status!: HTMLElement;
  private statusDot!: HTMLElement;
  private meta!: HTMLElement;
  private who!: HTMLElement;
  private pauseButton!: HTMLButtonElement;
  private sparkLine!: SVGElement;
  private sparkArea!: SVGElement;
  private sparkNote!: HTMLElement;
  private timings!: HTMLElement;
  private logBody!: HTMLElement;
  private raw!: HTMLElement;
  private showRaw = false;
  private tabTable!: HTMLButtonElement;
  private tabRaw!: HTMLButtonElement;
  private tableBox!: HTMLElement;
  private shownLog = '';
  private seenIds = new Set<number>();
  private connection: 'live' | 'reconnecting' = 'live';

  constructor(root: HTMLElement, actions: Actions) {
    this.root = root;
    this.actions = actions;
  }

  /** Builds the page for a new snapshot's models and clients. */
  build(st: State): void {
    this.root.replaceChildren();
    this.clientCards.clear();
    this.poolCards.clear();
    this.flows = [];
    this.kpis.clear();
    this.shownLog = '';
    // Requests already in the snapshot are history, not news: they do not flash.
    this.seenIds = new Set(st.recent.flatMap((r) => (r.id === undefined ? [] : [r.id])));
    st.clients.forEach((c, i) => this.colour.set(c.name, COLOURS[i % COLOURS.length] ?? '#9AA5B1'));
    this.root.append(this.header(st), this.kpiRow(), this.traffic(st), this.charts(), this.log());
  }

  /** Says whether the stream is connected, without losing what the page shows. */
  setConnection(c: 'live' | 'reconnecting'): void {
    this.connection = c;
  }

  private header(st: State): HTMLElement {
    this.statusDot = el('span', 'dot');
    this.status = el('span', 'status-text');
    this.meta = el('span', 'meta mono');
    this.who = el('span', 'who');
    this.pauseButton = el('button', 'btn btn-accent', { type: 'button' }) as HTMLButtonElement;
    this.pauseButton.addEventListener('click', () =>
      this.actions.pause(!this.pauseButton.dataset['paused'])
    );
    const out = el('button', 'btn', { type: 'button' }, ['Sign out']);
    out.addEventListener('click', () => this.actions.signOut());
    const right = el('div', 'row', {}, [this.who]);
    if (st.as === 'admin') right.append(this.pauseButton);
    right.append(out);
    return el('header', 'top', {}, [
      el('div', 'row', {}, [
        logo(),
        el('h1', '', {}, ['quartermaster']),
        el('div', 'pill', { 'role': 'status', 'aria-live': 'polite' }, [
          this.statusDot,
          this.status,
        ]),
        this.meta,
      ]),
      right,
    ]);
  }

  private kpiRow(): HTMLElement {
    const row = el('section', 'kpis', { 'aria-label': 'The last minute' });
    for (const [key, label, cls] of [
      ['answered', 'Answered', ''],
      ['running', 'Running now', 'cyan'],
      ['wait', 'Wait, median', 'amber'],
      ['run', 'Run, median', 'cyan'],
      ['tokens', 'Tokens', ''],
      ['refused', 'Refused', ''],
    ] as const) {
      const value = el('span', `kpi-value ${cls}`);
      const sub = el('span', 'kpi-sub');
      this.kpis.set(key, { value, sub });
      row.append(el('div', 'card kpi', {}, [el('span', 'label', {}, [label]), value, sub]));
    }
    return row;
  }

  private traffic(st: State): HTMLElement {
    const clients = el('div', 'col clients');
    for (const c of st.clients) {
      const card: ClientCard = {
        seen: el('span', 'small mono'),
        share: el('span'),
        due: el('span'),
        shareBar: el('div', 'bar fill'),
        dueMark: el('div', 'mark'),
        waiting: el('span'),
        held: el('span'),
        heldBar: el('div', 'bar fill held'),
      };
      card.shareBar.style.setProperty('background', this.colourOf(c.name));
      this.clientCards.set(c.name, card);
      const swatch = el('span', 'swatch');
      swatch.style.setProperty('background', this.colourOf(c.name));
      clients.append(
        el('div', 'card lane', {}, [
          el('div', 'spread', {}, [
            el('span', 'name', {}, [swatch, c.name]),
            el('span', 'small mono', {}, [`weight ${c.weight} · seen `, card.seen]),
          ]),
          el('div', 'stack', {}, [
            el('div', 'spread small', {}, [
              el('span', '', {}, ['share ', card.share]),
              el('span', '', {}, ['due ', card.due]),
            ]),
            el('div', 'track', {}, [card.shareBar, card.dueMark]),
          ]),
          el('div', 'stack', {}, [
            el('div', 'spread small', {}, [
              el('span', '', {}, ['waiting ', card.waiting]),
              card.held,
            ]),
            el('div', 'track thin', {}, [card.heldBar]),
          ]),
        ])
      );
    }

    const pools = el('div', 'col pools');
    for (const p of st.pools) {
      const card: PoolCard = {
        busy: el('span'),
        waiting: el('span'),
        slots: [],
        grid: el('div', 'slots'),
      };
      this.poolCards.set(p.name, card);
      pools.append(
        el('div', 'card lane', {}, [
          el('div', 'spread', {}, [
            el('span', 'name', {}, [
              p.roles.join(', ') || p.name,
              el('span', 'model mono', {}, [p.model]),
            ]),
            el('span', 'small', {}, [card.busy, ' · ', card.waiting]),
          ]),
          card.grid,
        ])
      );
    }

    // The lines between each client and the models it may use; each is lit while one of its
    // requests runs there.
    const lane = 152;
    const height = Math.max(st.clients.length, st.pools.length) * lane;
    const lines = svg('svg', {
      'viewBox': `0 0 150 ${height}`,
      'aria-hidden': 'true',
      'class': 'flows',
    });
    lines.style.setProperty('height', `${height}px`);
    st.clients.forEach((c, ci) => {
      st.pools.forEach((p, pi) => {
        if (!p.roles.some((r) => c.roles.includes(r))) return;
        const y1 = 68 + ci * lane;
        const y2 = 68 + pi * lane;
        const path = svg('path', {
          d: `M 0 ${y1} C 75 ${y1}, 75 ${y2}, 150 ${y2}`,
          stroke: this.colourOf(c.name),
          class: 'flow',
        });
        lines.append(path);
        this.flows.push({ client: c.name, pool: p.name, path });
      });
    });

    return el('section', 'stack', {}, [
      el('div', 'spread', {}, [
        el('h2', '', {}, ['Who is talking, and where it runs']),
        el('span', 'small', {}, [
          "Shares are slot time in the last 5 minutes, against each client's weight.",
        ]),
      ]),
      el('div', 'traffic', {}, [clients, el('div', 'flowcol', {}, [lines]), pools]),
    ]);
  }

  private charts(): HTMLElement {
    this.sparkArea = svg('polyline', { class: 'spark-area' });
    this.sparkLine = svg('polyline', { class: 'spark-line' });
    const spark = svg('svg', {
      'viewBox': '0 0 400 90',
      'class': 'spark',
      'role': 'img',
      'aria-label': 'Requests answered in each 5 second window over the last 3 minutes',
    });
    spark.append(this.sparkArea, this.sparkLine);
    this.sparkNote = el('span', 'small');
    this.timings = el('div', 'stack');
    return el('section', 'two', {}, [
      el('div', 'card stack', {}, [
        el('h2', '', {}, ['Answers every 5 seconds']),
        spark,
        this.sparkNote,
      ]),
      el('div', 'card stack', {}, [
        el('h2', '', {}, ['How long things take, by role']),
        this.timings,
        el('span', 'small', {}, [
          el('span', 'amber', {}, ['amber']),
          ' waiting for a slot, ',
          el('span', 'cyan', {}, ['cyan']),
          ' running on the model, medians of the last 5 minutes',
        ]),
      ]),
    ]);
  }

  private log(): HTMLElement {
    this.tabTable = el('button', 'btn tab', { 'type': 'button', 'aria-pressed': 'true' }, [
      'Table',
    ]) as HTMLButtonElement;
    this.tabRaw = el('button', 'btn tab', { 'type': 'button', 'aria-pressed': 'false' }, [
      'Raw JSON lines',
    ]) as HTMLButtonElement;
    this.tabTable.addEventListener('click', () => this.setRaw(false));
    this.tabRaw.addEventListener('click', () => this.setRaw(true));
    this.logBody = el('tbody');
    const head = el('tr');
    for (const [label, w] of [
      ['Time', '9%'],
      ['Outcome', '11%'],
      ['Status', '7%'],
      ['Reason', '12%'],
      ['Client', '10%'],
      ['Role', '9%'],
      ['Model', '18%'],
      ['Wait', '8%'],
      ['Run', '8%'],
      ['Tokens', '8%'],
    ] as const) {
      const th = el('th', '', { scope: 'col' }, [label]);
      th.style.setProperty('width', w);
      head.append(th);
    }
    this.tableBox = el('div', 'scroll', {}, [
      el('table', 't', {}, [el('thead', '', {}, [head]), this.logBody]),
    ]);
    this.raw = el('div', 'raw mono', { hidden: '' });
    return el('section', 'card stack', {}, [
      el('div', 'spread', {}, [
        el('h2', '', {}, [
          'Request log ',
          el('span', 'small', {}, ['no request or answer text, ever']),
        ]),
        el('div', 'row', {}, [this.tabTable, this.tabRaw]),
      ]),
      this.tableBox,
      this.raw,
    ]);
  }

  private setRaw(raw: boolean): void {
    this.showRaw = raw;
    this.tabTable.setAttribute('aria-pressed', String(!raw));
    this.tabRaw.setAttribute('aria-pressed', String(raw));
    this.tableBox.hidden = raw;
    this.raw.hidden = !raw;
    this.shownLog = '';
  }

  private colourOf(client: string): string {
    return this.colour.get(client) ?? '#9AA5B1';
  }

  /** Updates every number, bar and row from the state, at this browser's time. */
  update(st: State, localNow: number): void {
    const now = localNow + st.offset;
    const live = this.connection === 'live';
    text(
      this.status,
      !live ? 'Reconnecting' : st.paused ? 'Paused: holding new work, refusing none' : 'Serving'
    );
    this.statusDot.className = `dot ${!live ? 'dot-off' : st.paused ? 'dot-paused' : 'dot-live'}`;
    const up = Math.max(0, Math.floor((now - st.started) / 1000));
    const upText = `${Math.floor(up / 3600)}h ${String(Math.floor(up / 60) % 60).padStart(2, '0')}m`;
    text(
      this.meta,
      `up ${upText} · build ${st.build || 'unknown'} · ${st.clients.length} clients · ${st.pools.length} models`
    );
    text(
      this.who,
      st.as === 'admin' ? 'Signed in with the administration key' : 'Viewer key: read only'
    );
    text(this.pauseButton, st.paused ? 'Resume' : 'Pause');
    if (st.paused) this.pauseButton.dataset['paused'] = '1';
    else delete this.pauseButton.dataset['paused'];

    const m = lastMinute(st.recent, now);
    let running = 0;
    let waiting = 0;
    for (const l of st.live.values()) {
      if (l.state === 'running') running++;
      else waiting++;
    }
    this.kpi('answered', String(m.answered), 'in the last minute');
    this.kpi('running', String(running), `${waiting} waiting for a slot`);
    this.kpi('wait', duration(m.waitMedian), `95th ${duration(m.wait95)}`);
    this.kpi('run', duration(m.runMedian), `95th ${duration(m.run95)}`);
    this.kpi('tokens', m.tokens.toLocaleString('en'), 'in the last minute');
    this.kpi('refused', String(m.refused), 'in the last minute');
    this.kpis.get('refused')?.value.classList.toggle('red', m.refused > 0);

    const seen = lastSeen(st);
    for (const s of shares(st, now, 300_000)) {
      const card = this.clientCards.get(s.client);
      const c = st.clients.find((x) => x.name === s.client);
      if (!card || !c) continue;
      text(card.share, `${Math.round(s.used * 100)}%`);
      text(card.due, `${Math.round(s.due * 100)}%`);
      width(card.shareBar, s.used);
      card.dueMark.style.setProperty('left', `${Math.round(s.due * 1000) / 10}%`);
      const t = seen.get(c.name);
      const ago = t === undefined ? -1 : Math.round((now - t) / 1000);
      text(card.seen, ago < 0 ? 'not yet' : ago < 2 ? 'now' : `${duration(ago * 1000)} ago`);
      let n = 0;
      for (const l of st.live.values()) if (l.client === c.name && l.state === 'waiting') n++;
      const held = st.waiting[c.name] ?? 0;
      text(card.waiting, String(n));
      text(card.held, `${bytes(held)} of ${bytes(c.waiting_limit)}`);
      width(card.heldBar, held / c.waiting_limit);
      card.heldBar.classList.toggle('red', held / c.waiting_limit > 0.8);
    }

    const timings = timingsByRole(st, now);
    const medians = new Map(timings.map((t) => [t.role, t.run]));
    for (const p of st.pools) {
      const card = this.poolCards.get(p.name);
      if (!card) continue;
      const slots = slotsOf(st, p, now, medians);
      while (card.slots.length < slots.length) {
        const box: SlotBox = {
          box: el('div', 'slot'),
          client: el('span', 'slot-client'),
          elapsed: el('span', 'mono small'),
          bar: el('div', 'bar fill'),
        };
        box.box.append(
          el('div', 'spread small', {}, [box.client, box.elapsed]),
          el('div', 'track thin', {}, [box.bar])
        );
        card.slots.push(box);
        card.grid.append(box.box);
      }
      let busy = 0;
      slots.forEach((s, i) => {
        const box = card.slots[i];
        if (!box) return;
        box.box.classList.toggle('busy', s !== null);
        if (s === null) {
          text(box.client, 'idle');
          text(box.elapsed, '');
          width(box.bar, 0);
          box.client.style.removeProperty('color');
          return;
        }
        busy++;
        text(box.client, s.client);
        text(box.elapsed, duration(s.elapsed));
        width(box.bar, s.progress);
        box.bar.style.setProperty('background', this.colourOf(s.client));
        box.client.style.setProperty('color', this.colourOf(s.client));
      });
      text(card.busy, `${busy} of ${p.slots} slots busy`);
      const w = waitingFor(st, p.name);
      text(card.waiting, `${w} waiting`);
      card.waiting.classList.toggle('amber', w > 0);
    }

    for (const f of this.flows) {
      let on = false;
      for (const l of st.live.values())
        if (l.client === f.client && l.pool === f.pool && l.state === 'running') on = true;
      f.path.classList.toggle('on', on);
    }

    const windows = answersPerWindow(st.recent, now);
    const peak = Math.max(1, ...windows);
    const pts = windows.map(
      (v, i) =>
        `${((i * 400) / (windows.length - 1)).toFixed(1)},${(86 - (80 * v) / peak).toFixed(1)}`
    );
    this.sparkLine.setAttribute('points', pts.join(' '));
    this.sparkArea.setAttribute('points', `0,86 ${pts.join(' ')} 400,86`);
    text(this.sparkNote, `Last 3 minutes. Peak ${Math.max(...windows)} in one window.`);

    const longest = Math.max(1, ...timings.map((t) => t.wait + t.run));
    if (this.timings.children.length !== timings.length) {
      this.timings.replaceChildren(
        ...timings.map((t) => {
          const wait = el('div', 'bar seg amber-bg');
          const run = el('div', 'bar seg cyan-bg');
          return el('div', 'stack', { 'data-role': t.role }, [
            el('div', 'spread small', {}, [
              el('span', 'name-small', {}, [t.role]),
              el('span', 'timing-text'),
            ]),
            el('div', 'track split', {}, [wait, run]),
          ]);
        })
      );
    }
    timings.forEach((t, i) => {
      const row = this.timings.children[i];
      const label = row?.querySelector('.timing-text');
      const [wait, run] = Array.from(row?.querySelectorAll<HTMLElement>('.seg') ?? []);
      if (label)
        text(
          label,
          t.count === 0
            ? 'nothing answered yet'
            : `waited ${duration(t.wait)} · ran ${duration(t.run)}`
        );
      if (wait) width(wait, t.wait / longest);
      if (run) width(run, t.run / longest);
    });

    this.drawLog(st);
  }

  private kpi(key: string, value: string, sub: string): void {
    const k = this.kpis.get(key);
    if (!k) return;
    text(k.value, value);
    text(k.sub, sub);
  }

  /** Redraws the log only when a request has finished since it was last drawn. */
  private drawLog(st: State): void {
    const rows = st.recent.slice(-LOG_ROWS).reverse();
    const first = rows[0];
    const key = `${st.recent.length}:${first?.time ?? ''}:${first?.id ?? ''}:${this.showRaw}`;
    if (key === this.shownLog) return;
    this.shownLog = key;
    if (this.showRaw) {
      this.raw.replaceChildren(...rows.map((r) => el('div', 'raw-line', {}, [JSON.stringify(r)])));
      return;
    }
    this.logBody.replaceChildren(...rows.map((r) => this.row(r)));
  }

  private row(r: RequestRecord): HTMLElement {
    const fresh = r.id !== undefined && !this.seenIds.has(r.id);
    if (r.id !== undefined) this.seenIds.add(r.id);
    const ok = !refused(r) && r.status < 400;
    const client = el('td', 'strong', {}, [r.client || '(no client)']);
    if (r.client) client.style.setProperty('color', this.colourOf(r.client));
    const served = r.outcome === 'served';
    const tokens = (r.prompt_tokens ?? 0) + (r.completion_tokens ?? 0);
    return el('tr', fresh ? 'fresh' : '', {}, [
      el('td', 'mono muted', {}, [new Date(r.time).toLocaleTimeString('en-GB', { hour12: false })]),
      el('td', '', {}, [el('span', `chip ${ok ? 'chip-ok' : 'chip-bad'}`, {}, [r.outcome])]),
      el('td', 'mono', {}, [String(r.status)]),
      el('td', 'mono red', {}, [r.reason]),
      client,
      el('td', '', {}, [r.role]),
      el('td', 'mono muted', {}, [r.model]),
      el('td', 'mono', {}, [served || r.wait_ms > 0 ? duration(r.wait_ms) : '']),
      el('td', 'mono', {}, [served ? duration(r.run_ms) : '']),
      el('td', 'mono', {}, [tokens > 0 ? tokens.toLocaleString('en') : '']),
    ]);
  }
}

/** The mark beside the name. */
function logo(): SVGElement {
  const s = svg('svg', {
    'width': '34',
    'height': '34',
    'viewBox': '0 0 34 34',
    'aria-hidden': 'true',
  });
  s.append(
    svg('rect', {
      'x': '1',
      'y': '1',
      'width': '32',
      'height': '32',
      'rx': '8',
      'fill': 'none',
      'stroke': '#F2B84B',
      'stroke-width': '2',
    }),
    svg('path', {
      'd': 'M9 22 L17 10 L25 22 M12 18 H22',
      'fill': 'none',
      'stroke': '#F2B84B',
      'stroke-width': '2',
      'stroke-linecap': 'round',
    })
  );
  return s;
}
