import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type SyntheticEvent } from "react";
import { ApiError, api, unwrap, type Schemas } from "../../api/client";
import { formatDateTime, viewerZone } from "../../app/format";
import { useSession } from "../../app/session";
import { Dialog, ErrorNotice, Loading, Time, useNow } from "../../app/ui";
import { addDays, fromDateParam } from "./calendar";
import { onCallInterval, scheduleKeys, usePersonName, useShifts, type Schedule } from "./queries";
import { toInstant, toLocal } from "./times";

type Swap = Schemas["Swap"];
type Shift = Schemas["Shift"];
interface Period {
  starts_at: string;
  ends_at: string;
}

// How far ahead someone is shown shifts of theirs to offer.
const offerDays = 26 * 7;
// The API answers at most a year of shifts at once.
const mostDays = 365;
// A shift in return begins this long after the acceptance at the earliest.
const returnNotice = 24 * 60 * 60 * 1000;
// What the page suggests is a little later, so that there is time to accept.
const timeToAccept = 10 * 60 * 1000;

function useSwaps(schedule: string) {
  return useQuery({
    queryKey: scheduleKeys.swaps(schedule),
    queryFn: ({ signal }) => unwrap(api.GET("/api/v1/schedules/{name}/swaps", { params: { path: { name: schedule }, query: { limit: 200 } }, signal })),
    refetchInterval: onCallInterval,
  });
}

/**
 * The shifts that whoever is signed in has been given in return for one they
 * offered. Beacon sends no message about a swap, so this page says it first.
 */
export function ReturnShifts({ schedule }: { schedule: string }) {
  const me = useSession();
  const swaps = useSwaps(schedule);
  const given = (swaps.data?.swaps ?? []).filter((swap) => swap.state === "accepted" && swap.offered_by === me.email && swap.return !== null);
  return given.length > 0 && <GivenShifts schedule={schedule} swaps={given} />;
}

/**
 * The shifts say who is on call in the end: whoever got one in return may
 * have passed it on since, or a part of it.
 */
function GivenShifts({ schedule, swaps }: { schedule: string; swaps: Swap[] }) {
  const nameOf = usePersonName();
  const now = useNow();
  const { mine } = useMyShifts(schedule, (from) => addDays(from, mostDays));
  return mine.map((shift) => {
    const swap = swaps.find((one) => one.id === shift.swap_id);
    return (
      swap !== undefined &&
      new Date(shift.ends_at) > now && (
        <p key={shift.starts_at} className="notice notice-warning">
          <span>
            <strong>You are on call in return</strong> from <Time value={shift.starts_at} /> to <Time value={shift.ends_at} />. {nameOf(swap.accepted_by ?? "")} accepted your shift of{" "}
            <Time value={swap.starts_at} /> and gave you this one.
          </span>
        </p>
      )
    );
  });
}

/** The open offers and the accepted swaps of a schedule, and what the viewer may do about them. */
export function Swaps({ schedule }: { schedule: Schedule }) {
  const swaps = useSwaps(schedule.name);
  const [offering, setOffering] = useState(false);
  const [accepting, setAccepting] = useState<Swap | null>(null);
  const [cancelling, setCancelling] = useState<Swap | null>(null);

  return (
    <div className="stack-small">
      <p className="muted">
        Offer a shift of yours, or part of one, to the other members of the rotation. Nothing changes until somebody accepts. Beacon sends no message about swaps, so tell them.
      </p>
      {swaps.data === undefined && swaps.isPending && <Loading label="Loading the swaps" />}
      {swaps.isError && <ErrorNotice error={swaps.error} onRetry={() => void swaps.refetch()} />}
      {swaps.data !== undefined &&
        (swaps.data.swaps.length === 0 ? (
          <p className="muted">No shift is offered, and no swap is to come.</p>
        ) : (
          <ul className="override-list" aria-label="Swaps">
            {swaps.data.swaps.map((swap) => (
              <SwapRow key={swap.id} swap={swap} onAccept={() => setAccepting(swap)} onCancel={() => setCancelling(swap)} />
            ))}
          </ul>
        ))}
      <div className="row">
        <button type="button" className="button button-primary" onClick={() => setOffering(true)}>
          Offer a shift
        </button>
      </div>
      {offering && <OfferShift schedule={schedule} onClose={() => setOffering(false)} />}
      {accepting !== null && <AcceptSwap swap={accepting} onClose={() => setAccepting(null)} />}
      {cancelling !== null && <CancelSwap swap={cancelling} onClose={() => setCancelling(null)} />}
    </div>
  );
}

function SwapRow({ swap, onAccept, onCancel }: { swap: Swap; onAccept: () => void; onCancel: () => void }) {
  const nameOf = usePersonName();
  const me = useSession();
  const now = useNow();
  const offeredBy = nameOf(swap.offered_by);
  const acceptedBy = swap.accepted_by === null ? "" : nameOf(swap.accepted_by);
  const words = cancelWords(swap, me.email);
  // Either side can cancel a swap that has not begun, unless this is why not.
  const begins = Math.min(...[swap.starts_at, swap.return?.starts_at ?? swap.starts_at].map((at) => new Date(at).getTime()));
  const passedOn = swap.state === "accepted" && [swap.offered_by, swap.accepted_by].includes(me.email ?? "") && !swap.actions.includes("cancel") && begins > now.getTime();
  return (
    <li className="override-row">
      <div className="stack-small">
        <p>
          <strong>{swap.state === "accepted" ? `${acceptedBy} for ${offeredBy}` : offeredBy}</strong>{" "}
          <span className={swap.state === "accepted" ? "badge status-acknowledged" : "badge status-snoozed"}>{swap.state === "accepted" ? "Accepted" : "Offered"}</span>
        </p>
        <p>
          <Time value={swap.starts_at} /> to <Time value={swap.ends_at} />
        </p>
        {swap.return !== null && (
          <p>
            In return, {offeredBy} is on call <Time value={swap.return.starts_at} /> to <Time value={swap.return.ends_at} />
          </p>
        )}
        {swap.state === "offered" && (
          <p className="muted">
            To {swap.offered_to === null ? "any member of the rotation" : nameOf(swap.offered_to)}.{" "}
            {swap.return_within === null ? (
              "Takes no shift in return."
            ) : (
              <>
                Takes a shift in return between <Time value={swap.return_within.starts_at} /> and <Time value={swap.return_within.ends_at} />.
              </>
            )}
          </p>
        )}
        {swap.reason !== "" && <p className="muted">{swap.reason}</p>}
        {passedOn && <p className="muted">It cannot be cancelled now: time of it was passed on in a later swap, which has to be cancelled first.</p>}
      </div>
      <div className="row">
        {swap.actions.includes("accept") && (
          <button type="button" className="button button-primary" aria-label={`Accept the shift of ${offeredBy}`} onClick={onAccept}>
            Accept
          </button>
        )}
        {swap.actions.includes("cancel") && (
          <button type="button" className="button" aria-label={`${words.button} the ${swap.state === "accepted" ? "swap" : "shift"} of ${offeredBy}`} onClick={onCancel}>
            {words.button}
          </button>
        )}
      </div>
    </li>
  );
}

/** Cancelling is three things to the people who do it. tell is who should hear of it. */
function cancelWords(swap: Swap, me: string | null | undefined) {
  const mine = swap.offered_by === me;
  if (swap.state === "accepted") {
    return { button: "Cancel", title: "Cancel this swap?", confirm: "Cancel the swap", tell: mine ? swap.accepted_by : swap.offered_by, text: "Both sides of the swap are undone, and the schedule is as if it had never been made. An override that lies on top of it stays in force." };
  }
  if (mine) {
    return { button: "Withdraw", title: "Withdraw this offer?", confirm: "Withdraw the offer", tell: swap.offered_to, text: "Nobody can accept the shift any more. It stays yours." };
  }
  return { button: "Turn down", title: "Turn down this shift?", confirm: "Turn it down", tell: swap.offered_by, text: "The offer ends. The shift stays with whoever offered it." };
}

/** Part of a shift, as typed: the fields hold times on the device's clock. */
interface Part {
  shift: Period;
  starts: string;
  ends: string;
}

function wholeOf(shift: Period): Part {
  return { shift, starts: toLocal(shift.starts_at), ends: toLocal(shift.ends_at) };
}

/** What was left as it was is sent as it was: the fields hold minutes, and a shift can begin between two. */
function periodOf({ shift, starts, ends }: Part) {
  return {
    starts_at: starts === toLocal(shift.starts_at) ? shift.starts_at : (toInstant(starts) ?? ""),
    ends_at: ends === toLocal(shift.ends_at) ? shift.ends_at : (toInstant(ends) ?? ""),
  };
}

/** The shifts of whoever is signed in from now on, up to a moment. */
function useMyShifts(schedule: string, until: (now: Date) => Date) {
  const me = useSession();
  const [range] = useState(() => {
    const now = new Date();
    return { from: now, to: until(now) };
  });
  const shifts = useShifts(schedule, range.from, range.to);
  return { shifts, from: range.from, mine: (shifts.data?.shifts ?? []).filter((shift) => shift.user === me.email) };
}

/** Those of them that have not begun, which are the ones that can be swapped. */
function useOwnShifts(schedule: string, until: (now: Date) => Date) {
  const { shifts, from, mine } = useMyShifts(schedule, until);
  return { shifts, own: mine.filter((shift) => new Date(shift.starts_at) > from) };
}

function PartFields({ part, onChange, startsFault, endsFault }: { part: Part; onChange: (part: Part) => void; startsFault: boolean; endsFault: boolean }) {
  const ids = { starts: useId(), ends: useId(), zone: useId() };
  return (
    <>
      <div className="field">
        <label htmlFor={ids.starts}>Starts</label>
        <input id={ids.starts} className="input" type="datetime-local" required value={part.starts} onChange={(event) => onChange({ ...part, starts: event.target.value })} aria-describedby={ids.zone} aria-invalid={startsFault} />
      </div>
      <div className="field">
        <label htmlFor={ids.ends}>Ends</label>
        <input id={ids.ends} className="input" type="datetime-local" required value={part.ends} onChange={(event) => onChange({ ...part, ends: event.target.value })} aria-describedby={ids.zone} aria-invalid={endsFault} />
        <p className="hint" id={ids.zone}>
          The whole shift, or a part of it. Times are in the zone of your device, {viewerZone()}.
        </p>
      </div>
    </>
  );
}

function ShiftOptions({ shifts }: { shifts: Shift[] }) {
  return shifts.map((shift) => (
    <option key={shift.starts_at} value={shift.starts_at}>
      {formatDateTime(shift.starts_at)} to {formatDateTime(shift.ends_at)}
    </option>
  ));
}

function OfferShift({ schedule, onClose }: { schedule: Schedule; onClose: () => void }) {
  const me = useSession();
  const nameOf = usePersonName();
  const queryClient = useQueryClient();
  const ids = { shift: useId(), to: useId(), takes: useId(), after: useId(), before: useId(), within: useId(), reason: useId() };
  const { shifts, own } = useOwnShifts(schedule.name, (now) => addDays(now, offerDays));
  const members = [...new Set([...schedule.rotation.members, ...(schedule.pending?.rotation.members ?? [])])].filter((member) => member !== me.email);
  const [part, setPart] = useState<Part | null>(null);
  const [to, setTo] = useState("");
  const [takes, setTakes] = useState(false);
  const [after, setAfter] = useState("");
  const [before, setBefore] = useState("");
  const [reason, setReason] = useState("");

  const offer = useMutation({
    mutationFn: (chosen: Part) => {
      // Both dates are included, so the period ends when the day after begins.
      const last = fromDateParam(before);
      return unwrap(
        api.POST("/api/v1/schedules/{name}/swaps", {
          params: { path: { name: schedule.name } },
          body: {
            ...periodOf(chosen),
            offered_to: to === "" ? undefined : to,
            return_within: takes ? { starts_at: fromDateParam(after)?.toISOString() ?? "", ends_at: last === undefined ? "" : addDays(last, 1).toISOString() } : undefined,
            reason: reason.trim() === "" ? undefined : reason.trim(),
          },
        }),
      );
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: scheduleKeys.all });
      onClose();
    },
  });
  const fault = offer.error instanceof ApiError ? offer.error.field : undefined;

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    if (part !== null) {
      offer.mutate(part);
    }
  }

  return (
    <Dialog title={`Offer a shift of ${schedule.name}`} onClose={onClose}>
      {shifts.data === undefined && shifts.isPending && <Loading label="Loading your shifts" />}
      {shifts.isError && <ErrorNotice error={shifts.error} onRetry={() => void shifts.refetch()} />}
      {shifts.data !== undefined && own.length === 0 && (
        <>
          <p>You have no shift to come in the next {offerDays / 7} weeks. A shift that has begun cannot be swapped; an override can cover the rest of it.</p>
          <div className="row">
            <button type="button" className="button" onClick={onClose}>
              Close
            </button>
          </div>
        </>
      )}
      {own.length > 0 && (
        <form className="stack" onSubmit={submit}>
          <div className="field">
            <label htmlFor={ids.shift}>Your shift</label>
            <select
              id={ids.shift}
              className="input"
              required
              value={part?.shift.starts_at ?? ""}
              onChange={(event) => {
                const shift = own.find((one) => one.starts_at === event.target.value);
                setPart(shift === undefined ? null : wholeOf(shift));
              }}
            >
              <option value="" disabled>
                Choose a shift
              </option>
              <ShiftOptions shifts={own} />
            </select>
          </div>
          {part !== null && <PartFields part={part} onChange={setPart} startsFault={fault === "starts_at"} endsFault={fault === "ends_at"} />}
          <div className="field">
            <label htmlFor={ids.to}>Offer it to</label>
            <select id={ids.to} className="input" value={to} onChange={(event) => setTo(event.target.value)} aria-invalid={fault === "offered_to"}>
              <option value="">Any member of the rotation</option>
              {members.map((member) => (
                <option key={member} value={member}>
                  {nameOf(member)}
                </option>
              ))}
            </select>
          </div>
          <div className="stack-small">
            <label htmlFor={ids.takes} className="row">
              <input id={ids.takes} type="checkbox" checked={takes} onChange={(event) => setTakes(event.target.checked)} aria-describedby={takes ? ids.within : undefined} />
              I will take a shift in return
            </label>
            {takes && (
              <>
                <p className="hint" id={ids.within}>
                  Whoever accepts may give you any shift of theirs that lies inside these dates and begins at least 24 hours later. It takes effect at once: you are not asked again, and Beacon sends you no message.
                </p>
                <div className="field">
                  <label htmlFor={ids.after}>First day</label>
                  <input id={ids.after} className="input" type="date" required value={after} onChange={(event) => setAfter(event.target.value)} aria-invalid={fault === "return_within.starts_at"} />
                </div>
                <div className="field">
                  <label htmlFor={ids.before}>Last day</label>
                  <input id={ids.before} className="input" type="date" required value={before} onChange={(event) => setBefore(event.target.value)} aria-invalid={fault === "return_within.ends_at"} />
                </div>
              </>
            )}
          </div>
          <div className="field">
            <label htmlFor={ids.reason}>Reason (optional)</label>
            <input id={ids.reason} className="input" type="text" maxLength={500} value={reason} onChange={(event) => setReason(event.target.value)} aria-invalid={fault === "reason"} />
          </div>
          {offer.isError && <ErrorNotice error={offer.error} />}
          <div className="row">
            <button type="submit" className="button button-primary" disabled={offer.isPending}>
              {offer.isPending ? "Offering…" : "Offer the shift"}
            </button>
            <button type="button" className="button" onClick={onClose}>
              Close
            </button>
          </div>
        </form>
      )}
    </Dialog>
  );
}

function AcceptSwap({ swap, onClose }: { swap: Swap; onClose: () => void }) {
  const nameOf = usePersonName();
  const queryClient = useQueryClient();
  const [part, setPart] = useState<Part | null>(null);
  const [earliest] = useState(() => {
    const at = new Date(Date.now() + returnNotice + timeToAccept);
    at.setSeconds(0, 0);
    return at;
  });
  const accept = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/api/v1/schedules/{name}/swaps/{id}/accept", {
          params: { path: { name: swap.schedule, id: swap.id } },
          body: part === null ? {} : { return: periodOf(part) },
        }),
      ),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: scheduleKeys.all });
      onClose();
    },
  });
  const fault = accept.error instanceof ApiError ? accept.error.field : undefined;

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    accept.mutate();
  }

  return (
    <Dialog title={`Accept the shift of ${nameOf(swap.offered_by)}?`} onClose={onClose}>
      <form className="stack" onSubmit={submit}>
        <p>
          You will be on call for {swap.schedule} from <Time value={swap.starts_at} /> to <Time value={swap.ends_at} />. Both of you can cancel until the swap begins.
        </p>
        {swap.return_within !== null &&
          (new Date(swap.return_within.ends_at) > earliest ? (
            <ReturnFields schedule={swap.schedule} within={swap.return_within} earliest={earliest} part={part} onChange={setPart} fault={fault} />
          ) : (
            <p className="muted">It is too late to give a shift in return: the dates for it are over, or will be in 24 hours.</p>
          ))}
        {accept.isError && <ErrorNotice error={accept.error} />}
        <div className="row">
          <button type="submit" className="button button-primary" disabled={accept.isPending}>
            {accept.isPending ? "Accepting…" : "Accept the shift"}
          </button>
          <button type="button" className="button" onClick={onClose}>
            Not now
          </button>
        </div>
      </form>
    </Dialog>
  );
}

/** Which shift of one's own to give in return, of those that the offer has room for. */
function ReturnFields({ schedule, within, earliest, part, onChange, fault }: { schedule: string; within: Period; earliest: Date; part: Part | null; onChange: (part: Part | null) => void; fault: string | undefined }) {
  const ids = { shift: useId(), within: useId() };
  const { shifts, own } = useOwnShifts(schedule, (now) => {
    const most = addDays(now, mostDays);
    const end = new Date(within.ends_at);
    return end < most ? end : most;
  });
  // The part of each shift that lies inside the dates and begins late enough.
  const from = new Date(within.starts_at) < earliest ? earliest.toISOString() : within.starts_at;
  const room = own.flatMap((shift) => {
    const starts_at = new Date(shift.starts_at) < new Date(from) ? from : shift.starts_at;
    const ends_at = new Date(shift.ends_at) > new Date(within.ends_at) ? within.ends_at : shift.ends_at;
    return new Date(starts_at) < new Date(ends_at) ? [{ ...shift, starts_at, ends_at }] : [];
  });
  return (
    <>
      <div className="field">
        <label htmlFor={ids.shift}>Give a shift in return</label>
        <select
          id={ids.shift}
          className="input"
          value={part?.shift.starts_at ?? ""}
          aria-describedby={ids.within}
          aria-invalid={fault?.startsWith("return") === true}
          onChange={(event) => {
            const shift = room.find((one) => one.starts_at === event.target.value);
            onChange(shift === undefined ? null : wholeOf(shift));
          }}
        >
          <option value="">Nothing in return</option>
          <ShiftOptions shifts={room} />
        </select>
        <p className="hint" id={ids.within}>
          It must lie between <Time value={within.starts_at} /> and <Time value={within.ends_at} />, and begin at least 24 hours from now.{shifts.data !== undefined && room.length === 0 && " You have no such shift."}
        </p>
      </div>
      {shifts.isError && <ErrorNotice error={shifts.error} onRetry={() => void shifts.refetch()} />}
      {part !== null && <PartFields part={part} onChange={onChange} startsFault={fault === "return.starts_at"} endsFault={fault === "return.ends_at"} />}
    </>
  );
}

function CancelSwap({ swap, onClose }: { swap: Swap; onClose: () => void }) {
  const me = useSession();
  const nameOf = usePersonName();
  const queryClient = useQueryClient();
  const words = cancelWords(swap, me.email);
  const cancel = useMutation({
    mutationFn: () => unwrap(api.DELETE("/api/v1/schedules/{name}/swaps/{id}", { params: { path: { name: swap.schedule, id: swap.id } } })),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: scheduleKeys.all });
      onClose();
    },
  });
  return (
    <Dialog title={words.title} onClose={onClose}>
      <p>{words.text}</p>
      {words.tell !== null && (
        <p>
          <strong>Let {nameOf(words.tell)} know.</strong> Beacon sends no message about it.
        </p>
      )}
      {cancel.isError && <ErrorNotice error={cancel.error} />}
      <div className="row">
        <button type="button" className="button button-primary" disabled={cancel.isPending} onClick={() => cancel.mutate()}>
          {cancel.isPending ? "One moment…" : words.confirm}
        </button>
        <button type="button" className="button" onClick={onClose}>
          Keep it
        </button>
      </div>
    </Dialog>
  );
}
