import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
import { api, unwrap } from "../../api/client";
import { alertKeys, pollInterval } from "../../pages/alerts/queries";
import type { Mood } from "./art";

/**
 * What the face says, from two facts about the alerts:
 *
 * - asleep when no alert is open (every alert is resolved, or there is none);
 * - alarmed during an active incident: an alert that Beacon is paging
 *   someone about, with nobody responding yet (the API's `paging`: it fires,
 *   and its group's escalation has run a step and still waits);
 * - calm otherwise: alerts are open and someone has them, or nobody needs to
 *   be paged for them.
 *
 * A fact that is not known yet counts as calm, so that the face neither
 * sleeps nor alarms before the API has answered.
 */
export function moodOf({ open, paging }: { open: boolean | undefined; paging: boolean | undefined }): Mood {
  if (paging === true) {
    return "fire";
  }
  if (open === false) {
    return "sleep";
  }
  return "calm";
}

/** What moodOf says now, and what it was told. */
export interface MoodState {
  mood: Mood;
  /** Whether any alert is open, when known. */
  open: boolean | undefined;
  /** Whether any alert is paging, when known. */
  paging: boolean | undefined;
}

// A tab in the background asks less often: its favicon still follows.
const interval = () => (document.visibilityState === "hidden" ? pollInterval * 6 : pollInterval);

/**
 * The mood, kept up to date the way the views of alerts are: asked again
 * every few seconds, and at once when anyone acts on an alert, because the
 * keys are under alertKeys.all. When a refresh fails, what was known stays.
 */
export function useMood(): MoodState {
  const open = useQuery({
    queryKey: [...alertKeys.all, "mood", "open"],
    queryFn: ({ signal }) => unwrap(api.GET("/api/v1/alerts", { params: { query: { status: ["open"], limit: 1 } }, signal })),
    select: (answer) => answer.alerts.length > 0,
    refetchInterval: interval,
    refetchIntervalInBackground: true,
  });
  const paging = useQuery({
    queryKey: [...alertKeys.all, "mood", "paging"],
    queryFn: ({ signal }) => unwrap(api.GET("/api/v1/alerts", { params: { query: { paging: true, limit: 1 } }, signal })),
    select: (answer) => answer.alerts.length > 0,
    refetchInterval: interval,
    refetchIntervalInBackground: true,
  });
  return { mood: moodOf({ open: open.data, paging: paging.data }), open: open.data, paging: paging.data };
}

/** The favicon of each mood, served from the binary. */
export const faviconPaths: Readonly<Record<Mood, string>> = {
  sleep: "/icons/beacon-sleep.svg",
  calm: "/favicon.svg",
  fire: "/icons/beacon-fire.svg",
};

/** Makes the favicon of the page show the mood. */
export function useFavicon(mood: Mood): void {
  useEffect(() => {
    const link = document.querySelector<HTMLLinkElement>('link[rel="icon"][type="image/svg+xml"]');
    if (link !== null) {
      link.href = faviconPaths[mood];
    }
  }, [mood]);
}
