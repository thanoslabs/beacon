import { severityNames, statusNames, type Alert } from "./text";

export function StatusBadge({ status }: { status: Alert["status"] }) {
  return <span className={`badge status-${status}`}>{statusNames[status]}</span>;
}

export function SeverityBadge({ severity }: { severity: Alert["severity"] }) {
  return <span className={`badge severity-${severity}`}>{severityNames[severity]}</span>;
}

/** Says that a maintenance window keeps the alert quiet now, and until when. */
export function MaintenanceBadge({ alert }: { alert: Alert }) {
  if (alert.maintenance === null) {
    return null;
  }
  return (
    <span className="badge status-snoozed" title={alert.maintenance.reason}>
      In maintenance
    </span>
  );
}

/** "Inhibited", for an alert that a broader open alert holds back, or nothing. */
export function InhibitedBadge({ alert }: { alert: Alert }) {
  if (alert.inhibited_by === null) {
    return null;
  }
  return (
    <span className="badge status-snoozed" title={`Held back by the inhibition rule ${alert.inhibited_by.rule}`}>
      Inhibited
    </span>
  );
}

/**
 * "Paging", for an alert that Beacon is paging someone about while nobody
 * has responded yet, as the API says (paging), or nothing.
 */
export function PagingBadge({ alert }: { alert: Alert }) {
  if (!alert.paging) {
    return null;
  }
  return (
    <span className="badge badge-paging" title="Beacon is paging someone about this alert, and nobody has responded yet">
      Paging
    </span>
  );
}
