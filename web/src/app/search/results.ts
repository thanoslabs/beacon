// What the results of a search are called and where each one leads.
import type { Schemas } from "../../api/client";

export type SearchResult = Schemas["SearchResult"];
export type ResultKind = SearchResult["kind"];

/** The heading of each kind, in the order the API answers them. */
export const kindNames: Readonly<Record<ResultKind, string>> = {
  alert: "Alerts",
  note: "Notes",
  user: "People",
  team: "Teams",
  schedule: "Schedules",
  escalation_policy: "Escalation policies",
  routing_rule: "Routing rules",
  maintenance_window: "Maintenance windows",
  inhibition_rule: "Inhibition rules",
  source: "Sources",
  integration: "Integrations",
};

const kindOrder = Object.keys(kindNames) as ResultKind[];

/** The page of the app that shows a result, with the place on it. */
export function pathOf(result: SearchResult): string {
  const id = encodeURIComponent(result.id);
  switch (result.kind) {
    case "alert":
    case "note":
      return result.alert_id === null ? "/alerts" : `/alerts/${encodeURIComponent(result.alert_id)}`;
    case "user":
      return result.team === null ? "/teams" : `/teams#team-${encodeURIComponent(result.team)}`;
    case "team":
      return `/teams#team-${id}`;
    case "schedule":
      return `/schedules/${id}`;
    case "escalation_policy":
      return `/escalation-policies#policy-${id}`;
    case "routing_rule":
      return `/routing#rule-${id}`;
    case "inhibition_rule":
      return `/routing#inhibition-${id}`;
    case "maintenance_window":
      return "/maintenance";
    case "source":
      return "/integrations#sources";
    case "integration":
      return "/integrations#integrations";
  }
}

export interface ResultGroup {
  kind: ResultKind;
  name: string;
  results: SearchResult[];
}

/** The results by kind, in the order of the kinds, without empty kinds. */
export function groupResults(results: readonly SearchResult[]): ResultGroup[] {
  return kindOrder
    .map((kind) => ({ kind, name: kindNames[kind], results: results.filter((result) => result.kind === kind) }))
    .filter((group) => group.results.length > 0);
}

/** Whether a key press is the shortcut to search: Cmd+K, or Ctrl+K. */
export function isSearchShortcut(event: Pick<KeyboardEvent, "key" | "metaKey" | "ctrlKey" | "altKey" | "shiftKey">): boolean {
  return event.key.toLowerCase() === "k" && (event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey;
}

/** How the shortcut is written on this device. */
export function shortcutLabel(userAgent: string): string {
  return /mac|iphone|ipad/i.test(userAgent) ? "⌘K" : "Ctrl K";
}
