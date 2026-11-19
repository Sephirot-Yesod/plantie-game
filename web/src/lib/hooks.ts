import { useCallback, useEffect, useRef, useState } from "react";

import { dataStore, prefsStore, sessionStore } from "./state";
import { useStore } from "./store";

export interface Async<T> {
  data: T | undefined;
  error: unknown;
  loading: boolean;
  reload: () => void;
}

// Runs an async loader when `deps` change. While a reload is in flight the previous data
// stays on screen (no flicker when the Lab streams readings), and a slow earlier answer
// can never overwrite a newer one.
export function useAsync<T>(load: () => Promise<T>, deps: unknown[]): Async<T> {
  const [state, setState] = useState<{ data: T | undefined; error: unknown; loading: boolean }>({
    data: undefined,
    error: undefined,
    loading: true,
  });
  const [nonce, setNonce] = useState(0);
  const sequence = useRef(0);
  const loader = useRef(load);
  loader.current = load;

  useEffect(() => {
    const mine = ++sequence.current;
    setState((s) => ({ ...s, loading: true }));
    loader.current().then(
      (data) => {
        if (mine === sequence.current) setState({ data, error: undefined, loading: false });
      },
      (error: unknown) => {
        if (mine === sequence.current) setState((s) => ({ data: s.data, error, loading: false }));
      },
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  return { ...state, reload };
}

// The things nearly every screen's data depends on: who is signed in, the language (the
// API answers with localized text), and the "something changed on the server" counter.
export function useRefreshKeys(): unknown[] {
  const session = useStore(sessionStore);
  const prefs = useStore(prefsStore);
  const data = useStore(dataStore);
  return [session?.userId ?? "", prefs.lang, data.tick];
}
