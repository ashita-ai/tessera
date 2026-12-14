import { useEffect, useState } from "react";

export function useSearchTerm(input: string) {
  const value = input.trim();
  const [term, setTerm] = useState(value);
  useEffect(() => {
    const timer = window.setTimeout(() => setTerm(value), 180);
    return () => window.clearTimeout(timer);
  }, [value]);
  return value ? term : "";
}
