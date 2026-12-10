// The live view's entry: signing in, keeping the stream connected, and the pause switch (D-023).
//
// The key is kept in this browser's local storage, so the page opens straight to the view next
// time. It is only ever sent in the Authorization header to the page's own origin, which the
// page's policy enforces. Sign out removes it.

import './style.css';
import { apply, fromSnapshot, parseMessage, type State } from './model';
import { EventStreamParser } from './sse';
import { View } from './view';

const KEY = 'quartermaster.key';

const signIn = document.querySelector<HTMLFormElement>('#sign-in');
const keyInput = document.querySelector<HTMLInputElement>('#key');
const signInError = document.querySelector<HTMLElement>('#sign-in-error');
const app = document.querySelector<HTMLElement>('#app');
if (!signIn || !keyInput || !signInError || !app) throw new Error('the page is missing its parts');

let state: State | null = null;
let stream: AbortController | null = null;
const view = new View(app, {
  pause: (paused) => void setPaused(paused),
  signOut,
});

/** Shows the sign-in form, with a reason when there is one. */
function showSignIn(reason: string): void {
  stream?.abort();
  stream = null;
  state = null;
  app?.replaceChildren();
  if (app) app.hidden = true;
  if (signIn) signIn.hidden = false;
  if (signInError) signInError.textContent = reason;
  keyInput?.focus();
}

function signOut(): void {
  localStorage.removeItem(KEY);
  showSignIn('');
}

signIn.addEventListener('submit', (e) => {
  e.preventDefault();
  const key = keyInput.value.trim();
  if (key === '') return;
  localStorage.setItem(KEY, key);
  keyInput.value = '';
  signIn.hidden = true;
  app.hidden = false;
  void watch();
});

/** Turns the pause switch. The change comes back on the stream, so the page shows it from there. */
async function setPaused(paused: boolean): Promise<void> {
  const key = localStorage.getItem(KEY);
  if (!key) return;
  try {
    await fetch(paused ? '/api/pause' : '/api/resume', {
      method: 'POST',
      headers: { Authorization: `Bearer ${key}` },
    });
  } catch {
    // The stream says whether it took; a failed request leaves the switch as it was.
  }
}

/**
 * Keeps the stream open: connects, draws the snapshot, applies each message, and when the stream
 * ends for any reason but a refused key, connects again after a pause that grows to 10 seconds.
 */
async function watch(): Promise<void> {
  let delay = 1000;
  for (;;) {
    const key = localStorage.getItem(KEY);
    if (!key) return showSignIn('');
    const ctl = new AbortController();
    stream = ctl;
    try {
      const resp = await fetch('/api/events', {
        headers: { Authorization: `Bearer ${key}` },
        signal: ctl.signal,
      });
      if (resp.status === 401) {
        localStorage.removeItem(KEY);
        return showSignIn('That key is not a viewer or administration key for this gateway.');
      }
      if (resp.ok && resp.body) {
        delay = 1000;
        await read(resp.body);
      }
    } catch {
      // A dropped connection or a stopped gateway: try again below.
    }
    if (ctl.signal.aborted) return;
    view.setConnection('reconnecting');
    await new Promise((r) => setTimeout(r, delay));
    delay = Math.min(delay * 2, 10_000);
  }
}

/** Reads one stream to its end. */
async function read(body: ReadableStream<Uint8Array>): Promise<void> {
  const reader = body.getReader();
  // Decoded as a stream, so a character split between two pieces comes out whole.
  const decoder = new TextDecoder();
  const parser = new EventStreamParser();
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    for (const data of parser.push(decoder.decode(value, { stream: true }))) {
      const m = parseMessage(data);
      if (!m) continue;
      if (m.type === 'snapshot') {
        state = fromSnapshot(m, Date.now());
        view.build(state);
        view.setConnection('live');
      } else if (state) {
        apply(state, m, Date.now());
      }
    }
  }
}

// Four times a second: often enough for the slot timers to move smoothly, rarely enough to cost
// nothing.
setInterval(() => {
  if (state) view.update(state, Date.now());
}, 250);

if (localStorage.getItem(KEY)) {
  signIn.hidden = true;
  app.hidden = false;
  void watch();
} else {
  showSignIn('');
}
