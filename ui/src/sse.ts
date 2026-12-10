// Reads server-sent events from a stream that arrives in pieces of any size. The page reads the
// stream with fetch rather than EventSource because EventSource cannot send the key in a header,
// and a key in the address would be kept in the browser's history and in any log on the way.

/** Splits the text of an event stream into the data of each event, across chunk boundaries. */
export class EventStreamParser {
  private pending = '';
  private data: string[] = [];

  /** Takes the next piece of the stream and returns the data of every event it completed. */
  push(chunk: string): string[] {
    this.pending += chunk;
    const done: string[] = [];
    for (;;) {
      const end = this.pending.indexOf('\n');
      if (end < 0) break;
      // A line may end in \r\n as well as \n; the stream format allows both.
      const line = this.pending.slice(0, end).replace(/\r$/, '');
      this.pending = this.pending.slice(end + 1);
      if (line === '') {
        // A blank line ends an event. One with no data lines is a keep-alive and carries nothing.
        if (this.data.length > 0) done.push(this.data.join('\n'));
        this.data = [];
      } else if (line.startsWith('data:')) {
        // One space after the colon is part of the format, not of the data.
        this.data.push(line.slice(5).replace(/^ /, ''));
      }
      // Other fields (event, id, retry) and comments are not used by this stream.
    }
    return done;
  }
}
