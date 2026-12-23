import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, unwrap } from "../../api/client";
import type { components } from "../../api/schema";
import { alertKeys, pollInterval } from "../../pages/alerts/queries";
import type { Mood } from "./art";

/** The mood as the API answers it (GET /api/v1/mood). */
export type ApiMood = components["schemas"]["Mood"];

/**
 * The face of each mood that the API answers. The API decides the mood:
 * asleep when no alert is open, alarmed while an alert is paging (Beacon is
 * paging someone about it and nobody has responded yet), calm otherwise.
 */
export const faceOf: Readonly<Record<ApiMood, Mood>> = { asleep: "sleep", calm: "calm", alarmed: "fire" };

/** What the face shows, and whether it is still being found out. */
export interface MoodState {
  /**
   * The mood. unknown when the app cannot see the alerts: the last question
   * failed, or the last answer is too old. Never a guess.
   */
  mood: Mood;
  /** True until the first answer, or the first failure. */
  loading: boolean;
}

// A tab in the background asks less often: its favicon still follows.
const interval = () => (document.visibilityState === "hidden" ? pollInterval * 6 : pollInterval);

/**
 * How old the last answer may be before the mood is unknown: a few missed
 * questions, at the pace of the tab. A question that hangs ends no other
 * way. pace is the interval that was in force when the last answer was
 * asked for: an answer that a hidden tab had is judged by the slower pace it
 * was asked at, so a tab that comes back to view does not show unknown in
 * the moment before its next answer.
 */
export const staleAfter = (pace = interval()) => Math.max(pace, interval()) * 3;

/**
 * What the mood is, from the state of its question: the API's answer while
 * it is fresh, unknown when the question failed or the answer is too old,
 * and loading before the first answer, for at most staleAfter.
 */
export function moodOf(query: {
  data: ApiMood | undefined;
  failed: boolean;
  answeredAt: number;
  askedSince: number;
  now: number;
  /** The interval in force when the last answer was asked for. */
  pace?: number;
}): MoodState {
  const last = Math.max(query.answeredAt, query.askedSince);
  if (query.failed || query.now - last > staleAfter(query.pace)) {
    return { mood: "unknown", loading: false };
  }
  if (query.data === undefined) {
    return { mood: "calm", loading: true };
  }
  return { mood: faceOf[query.data], loading: false };
}

/** The time, again every few seconds, so that an answer can grow old. */
function useNow(every: number): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => {
      setNow(Date.now());
    }, every);
    return () => {
      clearInterval(timer);
    };
  }, [every]);
  return now;
}

/**
 * The mood, kept up to date the way the views of alerts are: asked again
 * every few seconds, in one request, and at once when anyone acts on an
 * alert, because the key is under alertKeys.all.
 */
export function useMood(): MoodState {
  const [askedSince] = useState(Date.now);
  const query = useQuery({
    queryKey: [...alertKeys.all, "mood"],
    queryFn: async ({ signal }) => {
      const pace = interval();
      return { ...(await unwrap(api.GET("/api/v1/mood", { signal }))), pace };
    },
    refetchInterval: interval,
    refetchIntervalInBackground: true,
  });
  const now = useNow(pollInterval);
  return moodOf({
    data: query.data?.mood,
    pace: query.data?.pace,
    failed: query.isError,
    answeredAt: query.dataUpdatedAt,
    askedSince,
    now: Math.max(now, query.dataUpdatedAt),
  });
}

/** The favicon of each mood, served from the binary. */
export const faviconPaths: Readonly<Record<Mood, string>> = {
  sleep: "/icons/beacon-sleep.svg",
  calm: "/favicon.svg",
  fire: "/icons/beacon-fire.svg",
  unknown: "/icons/beacon-unknown.svg",
};

/**
 * Makes the favicon of the page show the mood, and puts the plain one back
 * when the component that shows it goes, as at sign-out.
 */
export function useFavicon(mood: Mood): void {
  useEffect(() => {
    const link = document.querySelector<HTMLLinkElement>('link[rel="icon"][type="image/svg+xml"]');
    if (link === null) {
      return;
    }
    link.href = faviconPaths[mood];
    return () => {
      link.href = faviconPaths.calm;
    };
  }, [mood]);
}
