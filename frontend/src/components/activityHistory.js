// Runs one load at a time. A call that arrives while a load is running makes one more load run
// after it, so the list never keeps an answer older than the last change.
export function coalescedLoader(load) {
  let running = null;
  let again = false;
  return function run() {
    if (running) {
      again = true;
      return running;
    }
    running = (async () => {
      try {
        do {
          again = false;
          await load();
        } while (again);
      } finally {
        running = null;
      }
    })();
    return running;
  };
}

// A refresh for actions that change a History row: the shared lists first, then History itself.
export function refreshWithHistory(refresh, loadHistory) {
  return async () => {
    try {
      await refresh?.();
    } finally {
      await loadHistory();
    }
  };
}
