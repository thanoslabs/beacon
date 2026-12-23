import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, unwrap } from "../../api/client";

/** How long typing must pause before the API is asked. */
export const searchDelay = 200;

/** What was typed, once typing has paused. */
export function useSettled(text: string, delay = searchDelay): string {
  const [settled, setSettled] = useState(text);
  useEffect(() => {
    const timer = window.setTimeout(() => setSettled(text), delay);
    return () => window.clearTimeout(timer);
  }, [text, delay]);
  return settled;
}

/**
 * The results for some text, with the text they are for (q). Nothing is
 * asked for empty text. While new results come, the last ones stay, so the
 * list does not flicker: q says that they are for other text.
 */
export function useSearch(text: string) {
  const q = text.trim();
  return useQuery({
    queryKey: ["search", q],
    queryFn: async ({ signal }) => ({ q, ...(await unwrap(api.GET("/api/v1/search", { params: { query: { q } }, signal }))) }),
    enabled: q !== "",
    placeholderData: keepPreviousData,
    staleTime: 10_000,
  });
}
