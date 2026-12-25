import { useEffect, useState } from "react";

export function useLoadingTimeout(loading: boolean): boolean {
  const [timedOut, setTimedOut] = useState(false);

  useEffect(() => {
    setTimedOut(false);
    if (!loading) return;

    const timeout = setTimeout(() => setTimedOut(true), 30_000);
    return () => clearTimeout(timeout);
  }, [loading]);

  return loading && timedOut;
}
