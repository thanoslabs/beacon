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
      return `/integrations#source-${id}`;
    case "integration":
      return `/integrations#integration-${id}`;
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

/** Whether the device is one whose shortcuts use Cmd rather than Ctrl. */
export function isApple(userAgent: string): boolean {
  return /mac|iphone|ipad/i.test(userAgent);
}

/** The types of input that take text: a shortcut in one is the field's. */
const textInputs = new Set(["", "text", "search", "email", "url", "tel", "password", "number"]);

/** The attribute that marks Beacon's own search box. */
export const searchBoxAttribute = "data-search-box";

/**
 * Whether a key press is meant for a field that text is being typed in:
 * a text input, a textarea or an editable element. A checkbox, a radio
 * button, a button or a list is not such a field, and neither is Beacon's
 * own search box, where the shortcut is Beacon's too, so that the browser
 * does not take it to its own search.
 */
function typing(target: EventTarget | null): boolean {
  if (!(target instanceof Element) || target.closest(`[${searchBoxAttribute}]`) !== null) {
    return false;
  }
  if (target instanceof HTMLInputElement) {
    return textInputs.has(target.getAttribute("type")?.toLowerCase() ?? "");
  }
  return target instanceof HTMLTextAreaElement || target.closest('[contenteditable]:not([contenteditable="false"])') !== null;
}

/**
 * Whether a key press is the shortcut to search: Cmd+K on Apple devices and
 * Ctrl+K elsewhere, by the key's place on the keyboard, so that it is the
 * same key in every layout. It is left alone while someone types in a
 * field, where the browser or the field may have a use for it.
 */
export function isSearchShortcut(
  event: Pick<KeyboardEvent, "code" | "metaKey" | "ctrlKey" | "altKey" | "shiftKey" | "target">,
  apple: boolean,
): boolean {
  if (event.code !== "KeyK" || event.altKey || event.shiftKey) {
    return false;
  }
  const modifier = apple ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
  return modifier && !typing(event.target);
}

/** How the shortcut is written on this device. */
export function shortcutLabel(userAgent: string): string {
  return isApple(userAgent) ? "⌘K" : "Ctrl K";
}
