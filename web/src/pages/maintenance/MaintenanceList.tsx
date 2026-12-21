import { useState } from "react";
import { Link } from "react-router";
import { Dialog, Empty, ErrorNotice, Loading, PageHead, Time, useTitle } from "../../app/ui";
import { usePersonName } from "../schedules/queries";
import { MatcherList } from "../silences/Matchers";
import { useEndWindow, useWindows, type MaintenanceWindow } from "./queries";

const stateNames: Record<MaintenanceWindow["state"], string> = { active: "Active", pending: "Pending", ended: "Ended" };
const stateClasses: Record<MaintenanceWindow["state"], string> = { active: "status-snoozed", pending: "status-acknowledged", ended: "status-resolved" };
const repeatNames = { daily: "Every day", weekly: "Every week" };

/** What to call a window: its name in the files, or its reason. */
function windowName(window: MaintenanceWindow): string {
  return window.name ?? window.reason;
}

/** The maintenance windows in force and to come, and on request the ended ones. */
export function MaintenanceList() {
  useTitle("Maintenance windows");
  const [ended, setEnded] = useState(false);
  const windows = useWindows(ended);
  const [ending, setEnding] = useState<MaintenanceWindow | null>(null);

  return (
    <div className="page">
      <PageHead title="Maintenance windows">
        <Link className="button button-primary" to="/maintenance/new">
          New maintenance window
        </Link>
      </PageHead>
      <p className="muted">
        During a maintenance window, the alerts whose labels match are received and shown, marked as in maintenance, and page nobody. An alert that still fires when the window ends pages then. A window may happen once, or every day or week.
      </p>
      <label className="choice">
        <input type="checkbox" checked={ended} onChange={(event) => setEnded(event.target.checked)} />
        Also show windows that have ended
      </label>
      {windows.data === undefined && windows.isPending && <Loading label="Loading maintenance windows" />}
      {windows.isLoadingError && <ErrorNotice error={windows.error} onRetry={() => void windows.refetch()} />}
      {windows.isRefetchError && (
        <p className="notice notice-error" role="alert">
          This list could not be refreshed and may be out of date. Beacon keeps trying.
        </p>
      )}
      {windows.data !== undefined && windows.data.length === 0 && (
        <Empty title={ended ? "No maintenance windows" : "No maintenance window is active or pending"}>Every alert pages as its escalation policy says.</Empty>
      )}
      {windows.data !== undefined && windows.data.length > 0 && (
        <ul className="silence-list" aria-label="Maintenance windows">
          {windows.data.map((window) => (
            <WindowRow key={window.id ?? `file:${window.name ?? ""}`} window={window} onEnd={() => setEnding(window)} />
          ))}
        </ul>
      )}
      {ending !== null && <EndWindow window={ending} onClose={() => setEnding(null)} />}
    </div>
  );
}

function WindowRow({ window, onEnd }: { window: MaintenanceWindow; onEnd: () => void }) {
  const nameOf = usePersonName();
  const author = window.created_by !== null ? nameOf(window.created_by) : window.created_by_token !== null ? `API token ${window.created_by_token}` : "someone";
  return (
    <li className="card silence-row">
      <div className="stack-small">
        <p className="row">
          <span className={`badge ${stateClasses[window.state]}`}>{stateNames[window.state]}</span>
          {window.name !== null && <strong>{window.name}</strong>}
          {window.occurrence !== null && (
            <span>
              {window.state === "active" ? "Now, " : window.repeat !== null ? "Next, " : ""}
              <Time value={window.occurrence.starts_at} /> to <Time value={window.occurrence.ends_at} />
            </span>
          )}
        </p>
        {window.repeat !== null && (
          <p className="muted">
            {repeatNames[window.repeat]}, at the same time of day in {window.time_zone}
            {window.repeat_until !== null && (
              <>
                , until <Time value={window.repeat_until} />
              </>
            )}
          </p>
        )}
        <MatcherList matchers={window.matchers} />
        <p className="silence-comment">{window.reason}</p>
        {window.provisioned ? (
          <p className="muted">Managed in the configuration files: change them to change or end this window.</p>
        ) : (
          <p className="muted">
            Created by {author}
            {window.created_at !== null && (
              <>
                , <Time value={window.created_at} />
              </>
            )}
            {window.ended_at !== null && (
              <>
                ; ended <Time value={window.ended_at} />
              </>
            )}
          </p>
        )}
      </div>
      {!window.provisioned && window.state !== "ended" && (
        <button type="button" className="button" aria-label={`End the maintenance window: ${windowName(window)}`} onClick={onEnd}>
          End
        </button>
      )}
    </li>
  );
}

function EndWindow({ window, onClose }: { window: MaintenanceWindow; onClose: () => void }) {
  const end = useEndWindow();
  const id = window.id;
  return (
    <Dialog title="End this maintenance window?" onClose={onClose}>
      <p>
        {window.state === "active"
          ? "It ends now, with every occurrence it had to come. The alerts it was keeping quiet that still fire page at once."
          : "It ends now, and none of its occurrences will begin."}
      </p>
      <MatcherList matchers={window.matchers} />
      {end.isError && <ErrorNotice error={end.error} />}
      <div className="row">
        <button type="button" className="button button-primary" disabled={end.isPending || id === null} onClick={() => id !== null && end.mutate(id, { onSuccess: onClose })}>
          {end.isPending ? "Ending…" : "End the window"}
        </button>
        <button type="button" className="button" onClick={onClose}>
          Keep it
        </button>
      </div>
    </Dialog>
  );
}
