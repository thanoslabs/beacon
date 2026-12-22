import { useState } from "react";
import { Link } from "react-router";
import { ApiError } from "../../api/client";
import { Loading } from "../../app/ui";
import { InhibitedBadge, MaintenanceBadge, StatusBadge } from "../alerts/Badges";
import { alertSummary, alertTitle } from "../alerts/text";
import { usePreview, useSettled, type Matcher } from "./queries";

// The matchers of a silence or a maintenance window, which follow the same
// rules: the form has none of its own, and the preview asks the API.

const operators: { value: Matcher["operator"]; label: string }[] = [
  { value: "=", label: "= is" },
  { value: "!=", label: "!= is not" },
  { value: "=~", label: "=~ matches the pattern" },
  { value: "!~", label: "!~ does not match the pattern" },
];

export interface MatcherRow extends Matcher {
  /** What React tells the rows apart by. */
  key: number;
}

export const firstRows: MatcherRow[] = [{ key: 0, label: "alertname", operator: "=", value: "" }];

/** The matchers that the rows hold, as the API takes them. */
export function matchersOf(rows: MatcherRow[]): Matcher[] {
  return rows.map(({ label, operator, value }) => ({ label: label.trim(), operator, value }));
}

/** The rows of matchers, with the field the API named marked. */
export function MatcherFields({ rows, onChange, fault }: { rows: MatcherRow[]; onChange: (update: (rows: MatcherRow[]) => MatcherRow[]) => void; fault: string | undefined }) {
  const [nextKey, setNextKey] = useState(rows.reduce((top, row) => Math.max(top, row.key), 0) + 1);
  const setRows = onChange;
  function change(key: number, part: Partial<Matcher>) {
    setRows((current) => current.map((row) => (row.key === key ? { ...row, ...part } : row)));
  }
  return (
    <fieldset className="choices">
      <legend>Alerts whose labels match all of these</legend>
      {rows.map((row, index) => (
        <div key={row.key} className="matcher-row">
          <input
            className="input mono"
            aria-label={`Label of matcher ${index + 1}`}
            placeholder="label"
            required
            value={row.label}
            onChange={(event) => change(row.key, { label: event.target.value })}
            aria-invalid={fault === `matchers[${index}].label`}
            autoCapitalize="none"
            spellCheck={false}
          />
          <select
            className="input"
            aria-label={`Operator of matcher ${index + 1}`}
            value={row.operator}
            onChange={(event) =>
              change(row.key, {
                operator: event.target.value as Matcher["operator"],
              })
            }
          >
            {operators.map((operator) => (
              <option key={operator.value} value={operator.value}>
                {operator.label}
              </option>
            ))}
          </select>
          <input
            className="input mono"
            aria-label={`Value of matcher ${index + 1}`}
            placeholder={row.operator.includes("~") ? "pattern" : "value"}
            value={row.value}
            onChange={(event) => change(row.key, { value: event.target.value })}
            aria-invalid={fault === `matchers[${index}].value`}
            autoCapitalize="none"
            spellCheck={false}
          />
          <button type="button" className="button" aria-label={`Remove matcher ${index + 1}`} disabled={rows.length === 1} onClick={() => setRows((current) => current.filter((other) => other.key !== row.key))}>
            Remove
          </button>
        </div>
      ))}
      <div className="row">
        <button
          type="button"
          className="button"
          onClick={() => {
            setRows((current) => [...current, { key: nextKey, label: "", operator: "=", value: "" }]);
            setNextKey(nextKey + 1);
          }}
        >
          Add a matcher
        </button>
      </div>
      <p className="hint">
        A pattern is a regular expression that must match the whole value, as in Prometheus: <code>db[0-9]+</code> matches db1 and not db1-replica.
      </p>
    </fieldset>
  );
}

/**
 * Which open alerts the matchers match now, as Beacon works it out: the app
 * never matches by itself.
 */
export function MatcherPreview({ matchers, title, later }: { matchers: Matcher[]; title: string; later: string }) {
  const settled = useSettled(JSON.stringify(matchers));
  const asked = JSON.parse(settled) as Matcher[];
  // Nothing is asked until every matcher names a label.
  const ready = asked.every((matcher) => matcher.label !== "");
  const preview = usePreview(asked, ready);
  return (
    <section className="card" aria-labelledby="matcher-preview">
      <div className="card-body stack-small" aria-live="polite">
        <h2 id="matcher-preview">{title}</h2>
        {!ready && <p className="muted">Name a label in every matcher to see which alerts match.</p>}
        {ready && preview.isPending && <Loading label="Matching" />}
        {ready && preview.isError && (
          // A matcher that Beacon refuses, such as a broken pattern.
          <p className="notice notice-error">
            {preview.error instanceof ApiError && preview.error.field !== undefined ? `${preview.error.field}: ` : ""}
            {preview.error.message}
          </p>
        )}
        {ready && preview.data !== undefined && (
          <>
            <p>
              <strong>{preview.data.total === 0 ? "No open alert matches." : preview.data.total === 1 ? "1 open alert matches." : `${preview.data.total} open alerts match.`}</strong>{" "}
              {!preview.data.complete && "There are more open alerts than a preview looks through, so there may be more."}
            </p>
            {preview.data.total > 0 && (
              <ul className="stack-small">
                {preview.data.alerts.map((alert) => (
                  <li key={alert.id} className="row">
                    <Link to={`/alerts/${alert.id}`}>{alertTitle(alert)}</Link>
                    <StatusBadge status={alert.status} />
                    <MaintenanceBadge alert={alert} />
                    <InhibitedBadge alert={alert} />
                    {alertSummary(alert) !== undefined && <span className="muted">{alertSummary(alert)}</span>}
                  </li>
                ))}
              </ul>
            )}
            {preview.data.total > preview.data.alerts.length && <p className="muted">The newest {preview.data.alerts.length} are shown.</p>}
            <p className="hint">{later}</p>
          </>
        )}
      </div>
    </section>
  );
}
