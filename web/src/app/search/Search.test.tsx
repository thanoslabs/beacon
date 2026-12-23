import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Route, Routes, useLocation } from "react-router";
import { describe, expect, it, vi } from "vitest";
import { fakeApi, status } from "../../test/api";
import { grace, renderApp } from "../../test/render";
import { SearchBox } from "./SearchBox";
import { groupResults, isApple, isSearchShortcut, pathOf, searchBoxAttribute, shortcutLabel, type SearchResult } from "./results";

function result(over: Partial<SearchResult> & Pick<SearchResult, "kind" | "id" | "title">): SearchResult {
  return { detail: null, alert_id: null, status: null, team: null, ...over };
}

const disk = result({ kind: "alert", id: "a1", title: "DiskFull", detail: "The disk of db1 is full", alert_id: "a1", status: "firing", team: "platform" });
const answer = {
  complete: true,
  results: [
    disk,
    result({ kind: "note", id: "n1", title: "Rebooting db1", detail: "On DiskFull, by Grace", alert_id: "a1" }),
    result({ kind: "user", id: "u1", title: "Ada Lovelace", detail: "ada@example.com", team: "platform" }),
    result({ kind: "team", id: "platform", title: "Platform" }),
    result({ kind: "schedule", id: "platform primary", title: "platform primary", team: "platform" }),
  ],
};

/** Where the app is, to see where a result leads. */
function Where() {
  const location = useLocation();
  return <p data-testid="where">{location.pathname + location.hash}</p>;
}

function renderSearch() {
  return renderApp(
    <Routes>
      <Route
        path="*"
        element={
          <>
            <SearchBox />
            <Where />
          </>
        }
      />
    </Routes>,
    { as: grace },
  );
}

describe("search", () => {
  it("shows what the API found, grouped by kind, with the alert's state", async () => {
    const beacon = fakeApi({ "GET /api/v1/search": answer });
    const user = userEvent.setup();
    renderSearch();

    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    expect(box).toHaveAttribute("aria-expanded", "false");
    await user.type(box, "db1");
    const list = await screen.findByRole("listbox", { name: "Search results" });
    expect(box).toHaveAttribute("aria-expanded", "true");
    expect(within(list).getAllByRole("group").map((group) => within(group).getAllByRole("option").length)).toEqual([1, 1, 1, 1, 1]);
    expect(within(list).getByRole("group", { name: "Alerts" })).toHaveTextContent("DiskFullFiringThe disk of db1 is full");
    expect(within(list).getByRole("group", { name: "People" })).toHaveTextContent("Ada Lovelace");
    expect(await screen.findByText("5 results.")).toBeInTheDocument();
    // Typing pauses before the API is asked, and what was typed is sent.
    expect(beacon.callsTo("GET /api/v1/search").at(-1)?.search.get("q")).toBe("db1");
    expect(beacon.callsTo("GET /api/v1/search").length).toBeLessThanOrEqual(2);
  });

  it("moves through the results with the arrow keys and opens one with Enter", async () => {
    fakeApi({ "GET /api/v1/search": answer });
    const user = userEvent.setup();
    renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "platform");
    await screen.findByRole("listbox");

    const selected = () => screen.getAllByRole("option").find((option) => option.getAttribute("aria-selected") === "true");
    expect(selected()).toHaveTextContent("DiskFull");
    expect(box.getAttribute("aria-activedescendant")).toBe(selected()?.id);
    await user.keyboard("{ArrowDown}{ArrowDown}");
    expect(selected()).toHaveTextContent("Ada Lovelace");
    expect(box.getAttribute("aria-activedescendant")).toBe(selected()?.id);
    await user.keyboard("{ArrowUp}{ArrowUp}{ArrowUp}");
    expect(selected()).toHaveTextContent("platform primary");
    await user.keyboard("{Home}");
    expect(selected()).toHaveTextContent("DiskFull");
    await user.keyboard("{End}{Enter}");
    expect(screen.getByTestId("where")).toHaveTextContent("/schedules/platform%20primary");
  });

  it("opens no old result with Enter, and opens the first new one when it comes", async () => {
    let release: (() => void) | undefined;
    fakeApi({
      "GET /api/v1/search": (request: Request) => {
        const q = new URL(request.url).searchParams.get("q");
        if (q === "db1") {
          return answer;
        }
        // The answer for the new text is slow to come.
        return new Promise((resolve) => {
          release = () => resolve({ complete: true, results: [result({ kind: "team", id: "storage", title: "Storage" })] });
        });
      },
    });
    const user = userEvent.setup();
    renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "db1");
    await screen.findByRole("option", { name: /^DiskFull/ });

    await user.type(box, "x");
    await vi.waitFor(() => expect(release).toBeDefined());
    // The old results are still shown, and marked as busy.
    expect(screen.getByRole("listbox", { name: "Search results" })).toHaveAttribute("aria-busy", "true");
    await user.keyboard("{Enter}");
    // None of the old results is opened.
    expect(screen.getByTestId("where")).toHaveTextContent(/^\/$/);

    // The Enter is remembered: the first result of the text opens once it comes.
    release?.();
    await vi.waitFor(() => expect(screen.getByTestId("where")).toHaveTextContent("/teams#team-storage"));
  });

  it("forgets an Enter on old results once the text changes again", async () => {
    const releases: (() => void)[] = [];
    fakeApi({
      "GET /api/v1/search": (request: Request) => {
        const q = new URL(request.url).searchParams.get("q");
        if (q === "db1") {
          return answer;
        }
        return new Promise((resolve) => {
          releases.push(() => resolve({ complete: true, results: [result({ kind: "team", id: "storage", title: "Storage" })] }));
        });
      },
    });
    const user = userEvent.setup();
    renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "db1");
    await screen.findByRole("option", { name: /^DiskFull/ });
    await user.type(box, "x");
    await vi.waitFor(() => expect(releases).toHaveLength(1));
    await user.keyboard("{Enter}");
    await user.type(box, "y");
    for (const release of releases) {
      release();
    }
    await vi.waitFor(() => expect(releases).toHaveLength(2));
    releases[1]?.();
    await screen.findByRole("option", { name: /^Storage/ });
    expect(screen.getByTestId("where")).toHaveTextContent(/^\/$/);
  });

  it.each([
    ["fails", "failure"],
    ["finds nothing", "empty"],
    ["is left", "blur"],
  ] as const)("forgets an Enter on old results when the search %s, and opens nothing later", async (_, how) => {
    const storage = { complete: true, results: [result({ kind: "team", id: "storage", title: "Storage" })] };
    let release: (() => void) | undefined;
    let later = false;
    fakeApi({
      "GET /api/v1/search": (request: Request) => {
        if (new URL(request.url).searchParams.get("q") === "db1") {
          return answer;
        }
        if (later) {
          // A later answer for the same text, which has a result.
          return storage;
        }
        return new Promise((resolve) => {
          release = () =>
            resolve(how === "failure" ? status(503, { error: "unavailable" }) : how === "empty" ? { complete: true, results: [] } : storage);
        });
      },
    });
    const user = userEvent.setup();
    const { queryClient } = renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "db1");
    await screen.findByRole("option", { name: /^DiskFull/ });
    await user.type(box, "x");
    await vi.waitFor(() => expect(release).toBeDefined());
    await user.keyboard("{Enter}");
    if (how === "blur") {
      await user.tab();
    }
    release?.();
    if (how === "failure") {
      expect(await screen.findByText("unavailable")).toBeInTheDocument();
    } else if (how === "empty") {
      expect(await screen.findByText("Nothing found for “db1x”.")).toBeInTheDocument();
    } else {
      await screen.findByRole("option", { name: /^Storage/, hidden: true });
    }
    expect(screen.getByTestId("where")).toHaveTextContent(/^\/$/);

    // The search is asked again and now finds something: the Enter is long
    // forgotten, so nothing opens.
    later = true;
    await queryClient.refetchQueries();
    if (how !== "blur") {
      await screen.findByRole("option", { name: /^Storage/ });
    }
    expect(screen.getByTestId("where")).toHaveTextContent(/^\/$/);
  });

  it("says nothing was found for the text it searched, while newer text is on its way", async () => {
    let release: (() => void) | undefined;
    fakeApi({
      "GET /api/v1/search": (request: Request) =>
        new URL(request.url).searchParams.get("q") === "nothing"
          ? { results: [], complete: true }
          : new Promise((resolve) => {
              release = () => resolve({ results: [], complete: true });
            }),
    });
    const user = userEvent.setup();
    renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "nothing");
    expect(await screen.findByText("Nothing found for “nothing”.")).toBeInTheDocument();
    await user.type(box, " else");
    await vi.waitFor(() => expect(release).toBeDefined());
    expect(screen.getByText("Nothing found for “nothing”.")).toBeInTheDocument();
    release?.();
    expect(await screen.findByText("Nothing found for “nothing else”.")).toBeInTheDocument();
  });

  it("closes with Escape, then empties the box", async () => {
    fakeApi({ "GET /api/v1/search": answer });
    const user = userEvent.setup();
    renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "db1");
    await screen.findByRole("listbox");
    await user.keyboard("{Escape}");
    expect(box).toHaveAttribute("aria-expanded", "false");
    expect(box).toHaveValue("db1");
    await user.keyboard("{Escape}");
    expect(box).toHaveValue("");
  });

  it("opens a result that is clicked", async () => {
    fakeApi({ "GET /api/v1/search": answer });
    const user = userEvent.setup();
    renderSearch();
    await user.type(screen.getByRole("combobox", { name: "Search Beacon" }), "ada");
    await user.click(await screen.findByRole("option", { name: /Ada Lovelace/ }));
    expect(screen.getByTestId("where")).toHaveTextContent("/teams#team-platform");
  });

  it("says when nothing is found, when some kinds took too long, and when the search failed", async () => {
    const beacon = fakeApi({ "GET /api/v1/search": { results: [], complete: false } });
    const user = userEvent.setup();
    renderSearch();
    const box = screen.getByRole("combobox", { name: "Search Beacon" });
    await user.type(box, "nothing");
    expect(await screen.findByText("Nothing found for “nothing”.")).toBeInTheDocument();
    expect(screen.getByText(/took too long/)).toBeInTheDocument();

    beacon.on({ "GET /api/v1/search": () => status(400, { error: "must be between 1 and 200 characters", field: "q" }) });
    await user.type(box, "x");
    expect(await screen.findByText("must be between 1 and 200 characters")).toBeInTheDocument();
  });

  it("asks nothing for an empty box", async () => {
    const beacon = fakeApi({ "GET /api/v1/search": answer });
    const user = userEvent.setup();
    renderSearch();
    await user.type(screen.getByRole("combobox", { name: "Search Beacon" }), "   ");
    await new Promise((resolve) => setTimeout(resolve, 300));
    expect(beacon.callsTo("GET /api/v1/search")).toHaveLength(0);
  });

  it("shows text from alerts as text", async () => {
    fakeApi({ "GET /api/v1/search": { complete: true, results: [result({ kind: "alert", id: "a2", title: "<img src=x onerror=alert(1)>", alert_id: "a2", status: "firing" })] } });
    const user = userEvent.setup();
    renderSearch();
    await user.type(screen.getByRole("combobox", { name: "Search Beacon" }), "img");
    expect(await screen.findByRole("option", { name: /<img src=x onerror=alert\(1\)>/ })).toBeInTheDocument();
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("where a result leads", () => {
  it.each([
    [disk, "/alerts/a1"],
    [result({ kind: "note", id: "n1", title: "x", alert_id: "a9" }), "/alerts/a9"],
    [result({ kind: "user", id: "u1", title: "x" }), "/teams"],
    [result({ kind: "user", id: "u1", title: "x", team: "db" }), "/teams#team-db"],
    [result({ kind: "team", id: "db", title: "x" }), "/teams#team-db"],
    [result({ kind: "schedule", id: "a/b", title: "x" }), "/schedules/a%2Fb"],
    [result({ kind: "escalation_policy", id: "default", title: "x" }), "/escalation-policies#policy-default"],
    [result({ kind: "routing_rule", id: "db", title: "x" }), "/routing#rule-db"],
    [result({ kind: "inhibition_rule", id: "host-down", title: "x" }), "/routing#inhibition-host-down"],
    [result({ kind: "maintenance_window", id: "w", title: "x" }), "/maintenance"],
    [result({ kind: "source", id: "s", title: "x" }), "/integrations#source-s"],
    [result({ kind: "integration", id: "i", title: "x" }), "/integrations#integration-i"],
  ] as const)("%o leads to %s", (r, path) => {
    expect(pathOf(r)).toBe(path);
  });

  it("groups in the order of the kinds, whatever the order of the results", () => {
    const groups = groupResults([result({ kind: "source", id: "s", title: "s" }), disk, result({ kind: "source", id: "t", title: "t" })]);
    expect(groups.map((group) => [group.name, group.results.length])).toEqual([
      ["Alerts", 1],
      ["Sources", 2],
    ]);
  });
});

describe("the shortcut", () => {
  const key = (over: Partial<KeyboardEvent>, apple = false) =>
    isSearchShortcut({ code: "KeyK", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, target: document.body, ...over }, apple);

  it("is Ctrl+K, or Cmd+K on Apple devices, and nothing else", () => {
    expect(key({ ctrlKey: true })).toBe(true);
    expect(key({ metaKey: true })).toBe(false);
    expect(key({ metaKey: true }, true)).toBe(true);
    expect(key({ ctrlKey: true }, true)).toBe(false);
    expect(key({ ctrlKey: true, metaKey: true })).toBe(false);
    expect(key({})).toBe(false);
    expect(key({ ctrlKey: true, shiftKey: true })).toBe(false);
    expect(key({ ctrlKey: true, altKey: true })).toBe(false);
    expect(key({ ctrlKey: true, code: "KeyJ" })).toBe(false);
    expect(isApple("Mozilla/5.0 (Macintosh; Intel Mac OS X 15_0)")).toBe(true);
    expect(isApple("Mozilla/5.0 (X11; Linux x86_64)")).toBe(false);
    expect(shortcutLabel("Mozilla/5.0 (Macintosh; Intel Mac OS X 15_0)")).toBe("⌘K");
    expect(shortcutLabel("Mozilla/5.0 (X11; Linux x86_64)")).toBe("Ctrl K");
  });

  it("is the key in the place of K, whatever the layout writes there", () => {
    // On a Russian layout the key of K writes "л".
    const press = { code: "KeyK", key: "л", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false, target: document.body };
    expect(isSearchShortcut(press, false)).toBe(true);
  });

  it("is left to a field that someone types in", () => {
    const element = (tag: string, editable?: string) => {
      const el = document.createElement(tag);
      if (editable !== undefined) {
        el.setAttribute("contenteditable", editable);
      }
      return el;
    };
    const inside = (parent: HTMLElement) => parent.appendChild(document.createElement("p"));
    const input = (type: string) => {
      const el = document.createElement("input");
      el.setAttribute("type", type);
      return el;
    };
    expect(key({ ctrlKey: true, target: element("input") })).toBe(false);
    expect(key({ ctrlKey: true, target: input("email") })).toBe(false);
    expect(key({ ctrlKey: true, target: element("textarea") })).toBe(false);
    // Fields that take no text.
    expect(key({ ctrlKey: true, target: input("checkbox") })).toBe(true);
    expect(key({ ctrlKey: true, target: input("radio") })).toBe(true);
    expect(key({ ctrlKey: true, target: input("submit") })).toBe(true);
    expect(key({ ctrlKey: true, target: element("select") })).toBe(true);
    // Beacon's own search box: the shortcut stays Beacon's, not the browser's.
    const box = input("search");
    box.setAttribute(searchBoxAttribute, "");
    expect(key({ ctrlKey: true, target: box })).toBe(true);
    expect(key({ ctrlKey: true, target: inside(element("div", "true")) })).toBe(false);
    expect(key({ ctrlKey: true, target: inside(element("div", "false")) })).toBe(true);
    expect(key({ ctrlKey: true, target: element("button") })).toBe(true);
  });
});

