import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Schemas } from "../../api/client";
import { fakeApi, status } from "../../test/api";
import { scheduleOf, users } from "../../test/fixtures";
import { ada, grace, renderApp } from "../../test/render";
import { ReturnShifts, Swaps } from "./Swaps";

type Swap = Schemas["Swap"];

const path = "/api/v1/schedules/platform-primary/swaps";
const shiftsPath = "GET /api/v1/schedules/platform-primary/shifts";

const offer: Swap = {
  id: "5b0e7a64-0a3e-4b4e-8f0e-0d6f3b527a0e",
  schedule: "platform-primary",
  offered_by: "ada@example.com",
  offered_to: null,
  starts_at: "2026-12-28T09:00:00Z",
  ends_at: "2027-01-04T09:00:00Z",
  return_within: { starts_at: "2027-01-06T05:00:00Z", ends_at: "2027-02-01T05:00:00Z" },
  reason: "a week in the mountains",
  created_at: "2026-12-01T10:12:00Z",
  accepted_by: null,
  accepted_at: null,
  return: null,
  cancelled_by: null,
  cancelled_at: null,
  state: "offered",
  actions: ["accept"],
};
const accepted: Swap = {
  ...offer,
  state: "accepted",
  accepted_by: "grace@example.com",
  accepted_at: "2026-12-02T10:12:00Z",
  return: { starts_at: "2027-01-11T09:00:00Z", ends_at: "2027-01-18T09:00:00Z" },
  actions: ["cancel"],
};

const shift = (user: string, starts_at: string, ends_at: string) => ({ user, starts_at, ends_at, kind: "rotation", planned: true });
const shifts = {
  schedule: "platform-primary",
  from: "2026-12-17T12:00:00Z",
  to: "2027-06-17T12:00:00Z",
  shifts: [
    // In progress, and somebody else's: neither can be offered by Grace.
    shift("grace@example.com", "2026-12-14T09:00:00Z", "2026-12-21T09:00:00Z"),
    shift("ada@example.com", "2026-12-21T09:00:00Z", "2026-12-28T09:00:00Z"),
    shift("grace@example.com", "2026-12-28T09:00:30Z", "2027-01-04T09:00:00Z"),
    shift("grace@example.com", "2027-01-04T09:00:00Z", "2027-01-11T09:00:00Z"),
  ],
};

beforeEach(() => {
  vi.useFakeTimers({ now: new Date("2026-12-17T12:00:00Z"), toFake: ["Date"] });
});
afterEach(() => {
  vi.useRealTimers();
});

describe("the swaps of a schedule", () => {
  it("lists offers and accepted swaps, and offers only what the API allows", async () => {
    fakeApi({
      "GET /api/v1/users": users,
      [`GET ${path}`]: { swaps: [offer, { ...offer, id: "named", offered_to: "grace@example.com", return_within: null, actions: ["accept", "cancel"] }, { ...accepted, id: "accepted", actions: [] }] },
    });
    renderApp(<Swaps schedule={scheduleOf()} />, { as: grace });
    const rows = await within(await screen.findByRole("list", { name: "Swaps" })).findAllByRole("listitem");
    expect(rows).toHaveLength(3);
    await within(rows[0]!).findByText("Ada Example");
    expect(rows[0]).toHaveTextContent("To any member of the rotation. Takes a shift in return between Jan 6, 2027, 12:00 AM EST and Feb 1, 2027, 12:00 AM EST.");
    expect(rows[0]).toHaveTextContent("a week in the mountains");
    expect(within(rows[0]!).getAllByRole("button")).toHaveLength(1);
    expect(rows[1]).toHaveTextContent("To Grace Example. Takes no shift in return.");
    expect(within(rows[1]!).getByRole("button", { name: "Turn down the shift of Ada Example" })).toBeInTheDocument();
    expect(rows[2]).toHaveTextContent("Grace Example for Ada Example");
    expect(rows[2]).toHaveTextContent("In return, Ada Example is on call Jan 11, 2027");
    expect(within(rows[2]!).queryByRole("button")).not.toBeInTheDocument();
  });

  it("offers a part of a shift to one member, with dates for a shift in return", async () => {
    const beacon = fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [] }, [shiftsPath]: shifts, [`POST ${path}`]: () => status(201, offer) });
    const user = userEvent.setup();
    renderApp(<Swaps schedule={scheduleOf()} />, { as: grace });
    await user.click(await screen.findByRole("button", { name: "Offer a shift" }));
    const dialog = screen.getByRole("dialog", { name: "Offer a shift of platform-primary" });
    const choice = await within(dialog).findByLabelText("Your shift");
    // Grace's own two shifts to come, beside the one that says to choose.
    expect(within(choice).getAllByRole("option")).toHaveLength(3);
    await user.selectOptions(choice, "2026-12-28T09:00:30Z");
    expect(within(dialog).getByLabelText("Starts")).toHaveValue("2026-12-28T04:00");
    await user.clear(within(dialog).getByLabelText("Ends"));
    await user.type(within(dialog).getByLabelText("Ends"), "2026-12-30T18:00");
    expect(within(within(dialog).getByLabelText("Offer it to")).queryByRole("option", { name: "Grace Example" })).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText("Offer it to"), "ada@example.com");
    expect(within(dialog).queryByLabelText("First day")).not.toBeInTheDocument();
    await user.click(within(dialog).getByLabelText("I will take a shift in return"));
    expect(dialog).toHaveTextContent("you are not asked again, and Beacon sends you no message");
    await user.type(within(dialog).getByLabelText("First day"), "2027-01-06");
    await user.type(within(dialog).getByLabelText("Last day"), "2027-01-31");
    await user.click(within(dialog).getByRole("button", { name: "Offer the shift" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(beacon.callsTo(`POST ${path}`)[0]?.body).toEqual({
      // The start was left alone, so it is sent to the second.
      starts_at: "2026-12-28T09:00:30Z",
      ends_at: "2026-12-30T23:00:00.000Z",
      offered_to: "ada@example.com",
      // The last day is included.
      return_within: { starts_at: "2027-01-06T05:00:00.000Z", ends_at: "2027-02-01T05:00:00.000Z" },
    });
  });

  it("offers to anybody and for nothing unless told otherwise, and shows a refusal at the field", async () => {
    const beacon = fakeApi({
      "GET /api/v1/users": users,
      [`GET ${path}`]: { swaps: [] },
      [shiftsPath]: shifts,
      [`POST ${path}`]: () => status(400, { error: "you can offer only time on which you will be on call", field: "starts_at" }),
    });
    const user = userEvent.setup();
    renderApp(<Swaps schedule={scheduleOf()} />, { as: grace });
    await user.click(await screen.findByRole("button", { name: "Offer a shift" }));
    const dialog = screen.getByRole("dialog");
    await user.selectOptions(await within(dialog).findByLabelText("Your shift"), "2027-01-04T09:00:00Z");
    await user.click(within(dialog).getByRole("button", { name: "Offer the shift" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("you can offer only time on which you will be on call");
    expect(within(dialog).getByLabelText("Starts")).toHaveAttribute("aria-invalid", "true");
    expect(beacon.callsTo(`POST ${path}`)[0]?.body).toEqual({ starts_at: "2027-01-04T09:00:00Z", ends_at: "2027-01-11T09:00:00Z" });
  });

  it("says so when there is no shift to offer", async () => {
    fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [] }, [shiftsPath]: { ...shifts, shifts: shifts.shifts.slice(0, 2) } });
    const user = userEvent.setup();
    renderApp(<Swaps schedule={scheduleOf()} />, { as: grace });
    await user.click(await screen.findByRole("button", { name: "Offer a shift" }));
    expect(await within(screen.getByRole("dialog")).findByText(/You have no shift to come in the next 26 weeks/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Offer the shift" })).not.toBeInTheDocument();
  });

  it("accepts with a shift in return, cut to the dates of the offer", async () => {
    const beacon = fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [offer] }, [shiftsPath]: shifts, [`POST ${path}/${offer.id}/accept`]: accepted });
    const user = userEvent.setup();
    renderApp(<Swaps schedule={scheduleOf()} />, { as: grace });
    await user.click(await screen.findByRole("button", { name: "Accept the shift of Ada Example" }));
    const dialog = screen.getByRole("dialog", { name: "Accept the shift of Ada Example?" });
    const choice = within(dialog).getByLabelText("Give a shift in return");
    expect(choice).toHaveDisplayValue("Nothing in return");
    // Only one shift of Grace's reaches into the dates, and only in part.
    await waitFor(() => expect(within(choice).getAllByRole("option")).toHaveLength(2));
    await user.selectOptions(choice, "2027-01-06T05:00:00Z");
    expect(within(dialog).getByLabelText("Starts")).toHaveValue("2027-01-06T00:00");
    await user.click(within(dialog).getByRole("button", { name: "Accept the shift" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(beacon.callsTo(`POST ${path}/${offer.id}/accept`)[0]?.body).toEqual({ return: { starts_at: "2027-01-06T05:00:00Z", ends_at: "2027-01-11T09:00:00Z" } });
  });

  it("asks before it cancels, in the words of whoever does it", async () => {
    const beacon = fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [{ ...offer, actions: ["cancel"] }, { ...accepted, id: "accepted" }] }, [`DELETE ${path}/accepted`]: () => status(204) });
    const user = userEvent.setup();
    renderApp(<Swaps schedule={scheduleOf()} />, { as: ada });
    await user.click(await screen.findByRole("button", { name: "Withdraw the shift of Ada Example" }));
    // The offer is to everybody, so there is nobody to tell.
    expect(screen.getByRole("dialog", { name: "Withdraw this offer?" })).not.toHaveTextContent("Beacon sends no message");
    await user.click(screen.getByRole("button", { name: "Keep it" }));
    await user.click(screen.getByRole("button", { name: "Cancel the swap of Ada Example" }));
    expect(screen.getByRole("dialog", { name: "Cancel this swap?" })).toHaveTextContent("Both sides of the swap are undone");
    expect(screen.getByRole("dialog")).toHaveTextContent("Let Grace Example know. Beacon sends no message about it.");
    await user.click(screen.getByRole("button", { name: "Cancel the swap" }));
    await waitFor(() => expect(beacon.callsTo(`DELETE ${path}/accepted`)).toHaveLength(1));
    expect(beacon.callsTo(`DELETE ${path}/${offer.id}`)).toHaveLength(0);
  });

  it("says why a swap that was passed on cannot be cancelled, to its two people", async () => {
    const why = /passed on in a later swap, which has to be cancelled first/;
    const begun = { ...accepted, id: "begun", starts_at: "2026-12-17T09:00:00Z", actions: [] };
    fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [{ ...accepted, actions: [] }, begun, { ...accepted, id: "free" }] } });
    const mine = renderApp(<Swaps schedule={scheduleOf()} />, { as: ada });
    const rows = await within(await screen.findByRole("list", { name: "Swaps" })).findAllByRole("listitem");
    expect(rows[0]).toHaveTextContent(why);
    expect(rows[1]).not.toHaveTextContent(why);
    expect(rows[2]).not.toHaveTextContent(why);
    mine.unmount();
    fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [{ ...accepted, offered_by: "linus@example.com", actions: [] }] } });
    renderApp(<Swaps schedule={scheduleOf()} />, { as: ada });
    expect(await screen.findByRole("list", { name: "Swaps" })).not.toHaveTextContent(why);
  });

  it("moves a shift in return to the earliest time allowed, and shows none once the dates are over", async () => {
    const soon = { ...offer, return_within: { starts_at: "2026-12-17T05:00:00Z", ends_at: "2027-01-05T05:00:00Z" } };
    const late = { ...offer, id: "late", offered_by: "linus@example.com", return_within: { starts_at: "2026-12-10T05:00:00Z", ends_at: "2026-12-18T12:00:00Z" } };
    const mine = [shift("grace@example.com", "2026-12-18T11:59:00Z", "2026-12-19T09:00:00Z"), ...shifts.shifts];
    const beacon = fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [soon, late] }, [shiftsPath]: { ...shifts, shifts: mine }, [`POST ${path}/late/accept`]: accepted });
    const user = userEvent.setup();
    renderApp(<Swaps schedule={scheduleOf()} />, { as: grace });
    await user.click(await screen.findByRole("button", { name: "Accept the shift of Ada Example" }));
    const choice = within(screen.getByRole("dialog")).getByLabelText("Give a shift in return");
    await waitFor(() => expect(within(choice).getAllByRole("option")).toHaveLength(4));
    expect(within(choice).getAllByRole("option").map((option) => (option as HTMLOptionElement).value)).toEqual(["", "2026-12-18T12:10:00.000Z", "2026-12-28T09:00:30Z", "2027-01-04T09:00:00Z"]);
    await user.click(screen.getByRole("button", { name: "Not now" }));
    await user.click(screen.getByRole("button", { name: /Accept the shift of linus/i }));
    expect(screen.getByRole("dialog")).toHaveTextContent("It is too late to give a shift in return");
    expect(screen.queryByLabelText("Give a shift in return")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Accept the shift" }));
    await waitFor(() => expect(beacon.callsTo(`POST ${path}/late/accept`)[0]?.body).toEqual({}));
  });

  it("tells whoever offered, and nobody else, about the shift they got in return", async () => {
    const inReturn = (user: string, starts_at: string, ends_at: string, swap_id = "accepted") => ({ ...shift(user, starts_at, ends_at), kind: "override", swap_id });
    const api = (list: object[]) => fakeApi({ "GET /api/v1/users": users, [`GET ${path}`]: { swaps: [offer, { ...accepted, id: "accepted" }] }, [shiftsPath]: { ...shifts, shifts: list } });
    api([inReturn("grace@example.com", accepted.starts_at, accepted.ends_at), inReturn("ada@example.com", "2027-01-11T09:00:00Z", "2027-01-18T09:00:00Z")]);
    const mine = renderApp(<ReturnShifts schedule="platform-primary" />, { as: ada });
    expect(await screen.findAllByText(/You are on call in return/)).toHaveLength(1);
    await waitFor(() => expect(mine.container).toHaveTextContent("from Jan 11, 2027, 04:00 AM EST to Jan 18, 2027, 04:00 AM EST. Grace Example accepted your shift of Dec 28, 2026, 04:00 AM EST"));
    mine.unmount();

    // Part of it was passed on since: what is left is said.
    api([inReturn("ada@example.com", "2027-01-11T09:00:00Z", "2027-01-12T09:00:00Z"), inReturn("linus@example.com", "2027-01-12T09:00:00Z", "2027-01-18T09:00:00Z", "later")]);
    const part = renderApp(<ReturnShifts schedule="platform-primary" />, { as: ada });
    expect(await screen.findAllByText(/You are on call in return/)).toHaveLength(1);
    expect(part.container).toHaveTextContent("to Jan 12, 2027, 04:00 AM EST");
    part.unmount();

    // All of it was.
    let beacon = api([inReturn("linus@example.com", "2027-01-11T09:00:00Z", "2027-01-18T09:00:00Z", "later")]);
    const passed = renderApp(<ReturnShifts schedule="platform-primary" />, { as: ada });
    await waitFor(() => expect(beacon.callsTo(shiftsPath)).toHaveLength(1));
    expect(passed.container).toBeEmptyDOMElement();
    passed.unmount();

    beacon = api([]);
    const other = renderApp(<ReturnShifts schedule="platform-primary" />, { as: grace });
    await waitFor(() => expect(beacon.callsTo(`GET ${path}`)).toHaveLength(1));
    expect(other.container).toBeEmptyDOMElement();
  });
});
