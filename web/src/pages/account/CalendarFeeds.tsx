import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type SyntheticEvent } from "react";
import { api, unwrap, type Schemas } from "../../api/client";
import { Dialog, ErrorNotice, Loading, Time } from "../../app/ui";
import { useSchedules } from "../schedules/queries";

type CalendarFeed = Schemas["CalendarFeed"];

const feedsKey = ["me", "calendar-feeds"] as const;

function useIssueFeed(onDone?: () => void) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (schedule: string | null) => unwrap(api.POST("/api/v1/me/calendar-feeds", { body: schedule === null ? {} : { schedule } })),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: feedsKey });
      onDone?.();
    },
  });
}

const titleOf = (feed: CalendarFeed) => (feed.schedule === null ? "Your shifts" : `Everyone on ${feed.schedule}`);

/**
 * The addresses at which the person's calendar reads on-call shifts: their
 * own, and those of whole schedules. An address can be copied as often as
 * needed, and replaced when it got into the wrong hands.
 */
export function CalendarFeeds() {
  const feeds = useQuery({
    queryKey: feedsKey,
    queryFn: ({ signal }) => unwrap(api.GET("/api/v1/me/calendar-feeds", { signal })),
  });
  if (feeds.isPending) {
    return <Loading label="Loading your calendar links" />;
  }
  if (feeds.isError) {
    return <ErrorNotice error={feeds.error} onRetry={() => void feeds.refetch()} />;
  }
  const list = feeds.data.calendar_feeds;
  return (
    <div className="stack-small">
      {list.length > 0 && (
        <ul className="override-list" aria-label="Calendar links">
          {list.map((feed) => (
            <Feed key={feed.schedule ?? ""} feed={feed} />
          ))}
        </ul>
      )}
      <NewFeed existing={list} />
    </div>
  );
}

function Feed({ feed }: { feed: CalendarFeed }) {
  const title = titleOf(feed);
  // Which address was copied, so that a new one does not say "Copied".
  const [copied, setCopied] = useState("");
  const [replacing, setReplacing] = useState(false);
  const issue = useIssueFeed(() => setReplacing(false));
  return (
    <li className="override-row">
      <div className="stack-small">
        <p>
          <strong>{title}</strong> <span className="muted">link made on <Time value={feed.created_at} /></span>
        </p>
        <p>
          <code className="secret">{feed.url}</code>
        </p>
      </div>
      <div className="row">
        <button
          type="button"
          className="button"
          aria-label={`${copied === feed.url ? "Copied" : "Copy"} the link: ${title}`}
          onClick={() => {
            navigator.clipboard.writeText(feed.url).then(
              () => setCopied(feed.url),
              () => setCopied(""),
            );
          }}
        >
          {copied === feed.url ? "Copied" : "Copy"}
        </button>
        <button type="button" className="button" aria-label={`Regenerate the link: ${title}`} onClick={() => setReplacing(true)}>
          Regenerate
        </button>
      </div>
      {replacing && (
        <Dialog title={`Regenerate the link “${title}”?`} onClose={() => setReplacing(false)}>
          <p>The link you have now stops working at once. Every calendar that uses it must be given the new one.</p>
          {issue.isError && <ErrorNotice error={issue.error} />}
          <div className="row">
            <button type="button" className="button button-primary" disabled={issue.isPending} onClick={() => issue.mutate(feed.schedule)}>
              Regenerate the link
            </button>
            <button type="button" className="button" onClick={() => setReplacing(false)}>
              Keep it
            </button>
          </div>
        </Dialog>
      )}
    </li>
  );
}

// No schedule has this name: names begin with a letter.
const ownShifts = "-";

function NewFeed({ existing }: { existing: CalendarFeed[] }) {
  const schedules = useSchedules();
  const issue = useIssueFeed();
  const id = useId();
  const [chosen, setChosen] = useState("");
  const options = [{ value: ownShifts, label: "Your shifts" }, ...(schedules.data?.schedules ?? []).map((schedule) => ({ value: schedule.name, label: `Everyone on ${schedule.name}` }))].filter(
    ({ value }) => !existing.some((feed) => (feed.schedule ?? ownShifts) === value),
  );
  // What was chosen may have got its link meanwhile.
  const selected = options.some(({ value }) => value === chosen) ? chosen : (options[0]?.value ?? "");
  if (schedules.isError) {
    return <ErrorNotice error={schedules.error} onRetry={() => void schedules.refetch()} />;
  }
  if (options.length === 0) {
    return null;
  }
  function submit(event: SyntheticEvent) {
    event.preventDefault();
    issue.mutate(selected === ownShifts ? null : selected);
  }
  return (
    <form className="stack-small" onSubmit={submit}>
      <div className="field">
        <label htmlFor={id}>Shifts to show in your calendar</label>
        <select id={id} className="input" value={selected} onChange={(event) => setChosen(event.target.value)}>
          {options.map(({ value, label }) => (
            <option key={value} value={value}>
              {label}
            </option>
          ))}
        </select>
      </div>
      {issue.isError && <ErrorNotice error={issue.error} />}
      <div className="row">
        <button type="submit" className="button" disabled={issue.isPending}>
          Create a calendar link
        </button>
      </div>
    </form>
  );
}
