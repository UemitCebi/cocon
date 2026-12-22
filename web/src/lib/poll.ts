// Serialize refreshes. Pages own the cleanup and ignore late responses.
export function poll(
  load: () => Promise<boolean>,
  interval: number,
  fail: (message: string) => void,
) {
  let timeout: ReturnType<typeof setTimeout>,
    busy = false,
    done = false,
    delay = interval;
  async function refresh() {
    if (done || busy || document.hidden) return;
    busy = true;
    clearTimeout(timeout);
    try {
      done = !(await load()) || done;
      delay = interval;
    } catch (e) {
      if (!done) fail(String(e));
      delay = Math.min(delay * 2, 60000);
    } finally {
      busy = false;
      if (!done) timeout = setTimeout(refresh, delay);
    }
  }
  document.addEventListener("visibilitychange", refresh);
  void refresh();
  return () => {
    done = true;
    clearTimeout(timeout);
    document.removeEventListener("visibilitychange", refresh);
  };
}
