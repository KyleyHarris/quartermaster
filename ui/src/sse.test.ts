import { describe, expect, it } from 'vitest';
import { EventStreamParser } from './sse';

describe('EventStreamParser', () => {
  // A stream arrives in pieces cut anywhere: an event split across pieces must come out whole and
  // once, which a parser that read each piece on its own would break.
  it('joins an event split across pieces at any point', () => {
    const text = 'data: {"type":"tick"}\n\ndata: {"type":"done"}\n\n';
    for (let cut = 1; cut < text.length; cut++) {
      const p = new EventStreamParser();
      const got = [...p.push(text.slice(0, cut)), ...p.push(text.slice(cut))];
      expect(got, `cut at ${cut}`).toEqual(['{"type":"tick"}', '{"type":"done"}']);
    }
  });

  it('gives nothing for an event not yet ended by a blank line', () => {
    expect(new EventStreamParser().push('data: {"a":1}\n')).toEqual([]);
  });

  // Line ends of \r\n are allowed by the format; left in, the \r would break the JSON.
  it('reads lines that end in \\r\\n', () => {
    expect(new EventStreamParser().push('data: x\r\n\r\n')).toEqual(['x']);
  });

  it('joins several data lines of one event with a line break', () => {
    expect(new EventStreamParser().push('data: a\ndata: b\n\n')).toEqual(['a\nb']);
  });

  // Comments and blank keep-alives carry nothing and must not come out as empty events.
  it('skips comments, other fields and empty events', () => {
    expect(new EventStreamParser().push(': keep alive\n\nevent: x\nid: 3\n\ndata:y\n\n')).toEqual([
      'y',
    ]);
  });
});
