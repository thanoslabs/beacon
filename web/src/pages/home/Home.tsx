import { useEffect, useRef } from "react";
import { Link, useLocation } from "react-router";
import { useMood, type MoodState } from "../../app/beacon/mood";
import { SearchBox } from "../../app/search/SearchBox";
import { useTitle } from "../../app/ui";
import { Fire } from "./Fire";

/** The list of the alerts that Beacon is paging someone about: the active incidents. */
export const pagingPath = "/alerts?status=paging";

/** Where the quick filters lead. */
export const quickFilters: readonly { to: string; label: string }[] = [
  { to: pagingPath, label: "Paging now" },
  { to: "/alerts?status=firing", label: "Firing alerts" },
  { to: "/alerts", label: "Open alerts" },
  { to: "/on-call", label: "Who is on call" },
  { to: "/maintenance", label: "Maintenance windows" },
  { to: "/silences", label: "Silences" },
  { to: "/escalation-policies", label: "Escalation policies" },
];

/** What the face shows, in words, for whoever cannot see the fire. */
export function moodSentence({ mood, loading }: MoodState): string {
  if (loading) {
    return "Looking at the alerts…";
  }
  switch (mood) {
    case "sleep":
      return "All quiet: no alert is open.";
    case "fire":
      return "Active incident: Beacon is paging someone and nobody has responded yet.";
    case "calm":
      return "Alerts are open, and nobody is waiting to be paged.";
    case "unknown":
      return "Beacon cannot reach the alerts just now, so this page cannot say how things are. It keeps trying.";
  }
}

/**
 * The first page: the fire, whose face says how things are, above one box
 * that searches everything, and a few ways in to the other pages.
 */
export function Home() {
  useTitle("Home");
  // The same query as the frame's, which asks it for the favicon: it is
  // asked once.
  const mood = useMood();
  const input = useRef<HTMLInputElement>(null);
  const location = useLocation();
  const asked = (location.state as { search?: unknown } | null)?.search;

  // Arriving by the shortcut puts the keyboard in the box.
  useEffect(() => {
    if (asked !== undefined) {
      input.current?.focus();
    }
  }, [asked]);

  return (
    <div className="home" data-mood={mood.mood}>
      <h1 className="visually-hidden">Beacon</h1>
      <Fire mood={mood.mood} />
      <p className="home-mood" role="status">
        {moodSentence(mood)}
        {mood.mood === "fire" && (
          <>
            {" "}
            <Link to={pagingPath}>See the alerts that are paging</Link>
          </>
        )}
      </p>
      <SearchBox inputRef={input} />
      <nav className="chips" aria-label="Quick filters">
        <ul>
          {quickFilters.map((filter) => (
            <li key={filter.to}>
              <Link className="chip" to={filter.to}>
                {filter.label}
              </Link>
            </li>
          ))}
        </ul>
      </nav>
    </div>
  );
}
