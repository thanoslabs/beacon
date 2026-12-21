import { useId, useState, type SyntheticEvent } from "react";
import { Link, useNavigate } from "react-router";
import { ApiError } from "../../api/client";
import { viewerZone } from "../../app/format";
import { ErrorNotice, PageHead, useTitle } from "../../app/ui";
import { MatcherFields, MatcherPreview, firstRows, matchersOf, type MatcherRow } from "./MatcherEditor";
import { useCreateSilence } from "./queries";

const durations = [
  { value: "30m", label: "30 minutes" },
  { value: "1h", label: "1 hour" },
  { value: "2h", label: "2 hours" },
  { value: "4h", label: "4 hours" },
  { value: "8h", label: "8 hours" },
  { value: "1d", label: "1 day" },
  { value: "1w", label: "1 week" },
  { value: "", label: "Until a time I choose" },
];

/**
 * The form for a new silence, with a preview of the open alerts it would
 * keep quiet now. What a matcher matches is Beacon's to say, so the preview
 * asks the API and the form has no rules of its own.
 */
export function NewSilence() {
  useTitle("New silence");
  const navigate = useNavigate();
  const create = useCreateSilence();
  const ids = { duration: useId(), ends: useId(), comment: useId(), zone: useId() };
  const [rows, setRows] = useState<MatcherRow[]>(firstRows);
  const [duration, setDuration] = useState("2h");
  const [ends, setEnds] = useState("");
  const [comment, setComment] = useState("");

  const matchers = matchersOf(rows);

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    const endsAt = duration === "" && ends !== "" ? new Date(ends).toISOString() : undefined;
    create.mutate(
      { matchers, duration: duration === "" ? undefined : duration, ends_at: endsAt, comment: comment.trim() },
      { onSuccess: () => void navigate("/silences") },
    );
  }

  // The API names the part at fault, such as matchers[1].value.
  const fault = create.error instanceof ApiError ? create.error.field : undefined;

  return (
    <div className="page">
      <p>
        <Link to="/silences">← Silences</Link>
      </p>
      <PageHead title="New silence" />
      <div className="columns">
        <form className="card" onSubmit={submit} aria-label="New silence">
          <div className="card-body stack">
            <MatcherFields rows={rows} onChange={setRows} fault={fault} />

            <div className="field">
              <label htmlFor={ids.duration}>For how long, from now</label>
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
                <input id={ids.ends} className="input" type="datetime-local" required value={ends} onChange={(event) => setEnds(event.target.value)} aria-describedby={ids.zone} aria-invalid={fault === "ends_at"} />
                <p className="hint" id={ids.zone}>
                  In the zone of your device, {viewerZone()}.
                </p>
              </div>
            )}
            <div className="field">
              <label htmlFor={ids.comment}>Why</label>
              <textarea id={ids.comment} className="input" rows={3} required maxLength={1000} value={comment} onChange={(event) => setComment(event.target.value)} aria-invalid={fault === "comment"} />
              <p className="hint">Shown to everyone who wonders why Beacon is quiet.</p>
            </div>
            {create.isError && <ErrorNotice error={create.error} />}
            <div className="row">
              <button type="submit" className="button button-primary" disabled={create.isPending}>
                {create.isPending ? "Creating…" : "Create the silence"}
              </button>
              <Link className="button" to="/silences">
                Cancel
              </Link>
            </div>
          </div>
        </form>
        <MatcherPreview matchers={matchers} title="Open alerts this would silence now" later="Alerts that fire later and match are silenced too." />
      </div>
    </div>
  );
}
