import { useId, useState, type SyntheticEvent } from "react";
import { Link, useNavigate } from "react-router";
import { ApiError } from "../../api/client";
import { instantIn, viewerZone } from "../../app/format";
import { ErrorNotice, PageHead, useTitle } from "../../app/ui";
import { MatcherFields, MatcherPreview, firstRows, matchersOf, type MatcherRow } from "../silences/MatcherEditor";
import { useCreateWindow } from "./queries";

const durations = [
  { value: "30m", label: "30 minutes" },
  { value: "1h", label: "1 hour" },
  { value: "2h", label: "2 hours" },
  { value: "4h", label: "4 hours" },
  { value: "8h", label: "8 hours" },
  { value: "", label: "Until a time I choose" },
];

const repeats = [
  { value: "", label: "Once" },
  { value: "daily", label: "Every day" },
  { value: "weekly", label: "Every week" },
] as const;

/**
 * A time typed in a datetime-local field as the API takes it: on the clocks
 * of zone, or of the device when there is none. A zone the browser does not
 * know is the API's to refuse, so the time is then read on the device's.
 */
function instant(value: string, zone?: string): string | undefined {
  if (value === "") {
    return undefined;
  }
  return (zone !== undefined ? instantIn(value, zone) : undefined) ?? new Date(value).toISOString();
}

/**
 * The form for a new maintenance window, with a preview of the open alerts it
 * would keep quiet now. Like a silence's, it has no rules of its own.
 */
export function NewMaintenance() {
  useTitle("New maintenance window");
  const navigate = useNavigate();
  const create = useCreateWindow();
  const ids = { starts: useId(), duration: useId(), ends: useId(), repeat: useId(), until: useId(), zone: useId(), zoneHint: useId(), reason: useId(), device: useId() };
  const [rows, setRows] = useState<MatcherRow[]>(firstRows);
  const [starts, setStarts] = useState("");
  const [duration, setDuration] = useState("2h");
  const [ends, setEnds] = useState("");
  const [repeat, setRepeat] = useState<"" | "daily" | "weekly">("");
  const [until, setUntil] = useState("");
  const [zone, setZone] = useState(viewerZone);
  const [reason, setReason] = useState("");

  const matchers = matchersOf(rows);

  // Going from once to repeating, or back, changes the zone the times are
  // read in, so the times typed so far are cleared rather than taken to
  // mean another moment.
  function changeRepeat(next: typeof repeat) {
    if ((next === "") !== (repeat === "")) {
      setStarts("");
      setEnds("");
      setUntil("");
    }
    setRepeat(next);
  }

  // A window that repeats keeps its time of day in its own zone, so the times
  // of the form are read on that zone's clocks; one that happens once on the
  // device's.
  const timesZone = repeat === "" ? undefined : zone.trim();

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    create.mutate(
      {
        matchers,
        starts_at: instant(starts, timesZone),
        duration: duration === "" ? undefined : duration,
        ends_at: duration === "" ? instant(ends, timesZone) : undefined,
        repeat: repeat === "" ? null : repeat,
        repeat_until: repeat === "" ? undefined : instant(until, timesZone),
        time_zone: timesZone,
        reason: reason.trim(),
      },
      { onSuccess: () => void navigate("/maintenance") },
    );
  }

  // The API names the part at fault, such as matchers[1].value.
  const fault = create.error instanceof ApiError ? create.error.field : undefined;

  return (
    <div className="page">
      <p>
        <Link to="/maintenance">← Maintenance windows</Link>
      </p>
      <PageHead title="New maintenance window" />
      <div className="columns">
        <form className="card" onSubmit={submit} aria-label="New maintenance window">
          <div className="card-body stack">
            <MatcherFields rows={rows} onChange={setRows} fault={fault} />

            <div className="field">
              <label htmlFor={ids.repeat}>Happens</label>
              <select id={ids.repeat} className="input" value={repeat} onChange={(event) => changeRepeat(event.target.value as typeof repeat)} aria-invalid={fault === "repeat"}>
                {repeats.map((choice) => (
                  <option key={choice.value} value={choice.value}>
                    {choice.label}
                  </option>
                ))}
              </select>
            </div>
            {repeat !== "" && (
              <div className="field">
                <label htmlFor={ids.zone}>Time zone of the occurrences</label>
                <input id={ids.zone} className="input" required value={zone} onChange={(event) => setZone(event.target.value)} aria-describedby={ids.zoneHint} aria-invalid={fault === "time_zone"} autoCapitalize="none" spellCheck={false} />
                <p className="hint" id={ids.zoneHint}>
                  Each occurrence begins at the same time of day in this zone, across changes of the clock. An IANA name, such as Europe/Berlin.
                </p>
              </div>
            )}
            <div className="field">
              <label htmlFor={ids.starts}>Starts</label>
              <input id={ids.starts} className="input" type="datetime-local" value={starts} onChange={(event) => setStarts(event.target.value)} aria-describedby={ids.device} aria-invalid={fault === "starts_at"} />
              <p className="hint" id={ids.device}>
                Now when left empty. {timesZone !== undefined ? `Times are on the clocks of ${timesZone}, the zone of the occurrences.` : `Times are in the zone of your device, ${viewerZone()}.`}
              </p>
            </div>
            <div className="field">
              <label htmlFor={ids.duration}>For how long</label>
              <select id={ids.duration} className="input" value={duration} onChange={(event) => setDuration(event.target.value)} aria-invalid={fault === "duration"}>
                {durations.map((choice) => (
                  <option key={choice.value} value={choice.value}>
                    {choice.label}
                  </option>
                ))}
              </select>
            </div>
            {duration === "" && (
              <div className="field">
                <label htmlFor={ids.ends}>Ends</label>
                <input id={ids.ends} className="input" type="datetime-local" required value={ends} onChange={(event) => setEnds(event.target.value)} aria-describedby={ids.device} aria-invalid={fault === "ends_at"} />
              </div>
            )}
            {repeat !== "" && (
              <div className="field">
                <label htmlFor={ids.until}>Repeats until</label>
                <input id={ids.until} className="input" type="datetime-local" value={until} onChange={(event) => setUntil(event.target.value)} aria-describedby={ids.device} aria-invalid={fault === "repeat_until"} />
                <p className="hint">For as long as the window is not ended when left empty.</p>
              </div>
            )}
            <div className="field">
              <label htmlFor={ids.reason}>Why</label>
              <textarea id={ids.reason} className="input" rows={3} required maxLength={1000} value={reason} onChange={(event) => setReason(event.target.value)} aria-invalid={fault === "reason"} />
              <p className="hint">Shown beside every alert the window keeps quiet.</p>
            </div>
            {create.isError && <ErrorNotice error={create.error} />}
            <div className="row">
              <button type="submit" className="button button-primary" disabled={create.isPending}>
                {create.isPending ? "Creating…" : "Create the window"}
              </button>
              <Link className="button" to="/maintenance">
                Cancel
              </Link>
            </div>
          </div>
        </form>
        <MatcherPreview matchers={matchers} title="Open alerts this would keep quiet now" later="Alerts that fire during the window and match are kept quiet too, and page when it ends if they still fire." />
      </div>
    </div>
  );
}
