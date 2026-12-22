import { deliver, expect, expectAccessible, signIn, signOut, test, unique } from "./helpers";

test("the home page searches everything, and its face follows the alerts without a reload", async ({ page, request }) => {
  await signIn(page, "grace");
  const box = page.getByRole("combobox", { name: "Search Beacon" });
  await expect(box).toBeVisible();
  await expect(page.getByRole("link", { name: "Home" })).toHaveAttribute("aria-current", "page");
  await expect(page.locator("canvas.fire")).toHaveAttribute("aria-hidden", "true");
  await expectAccessible(page);

  // An alert arrives and pages someone: the face alarms, and so does the
  // favicon, on the page that is already open.
  const name = unique("E2ESearchable");
  const id = await deliver(request, { labels: { alertname: name, host: "db1", severity: "critical" }, annotations: { summary: "Searchable from the home page" } });
  await expect(page.getByText(/^Active incident/)).toBeVisible();
  await expect(page.locator("canvas.fire")).toHaveAttribute("data-mood", "fire");
  await expect(page.locator('link[rel="icon"][type="image/svg+xml"]')).toHaveAttribute("href", "/icons/beacon-fire.svg");

  // The page leads to the alerts that are paging, each marked so.
  await page.getByRole("link", { name: "See the alerts that are paging" }).click();
  await expect(page).toHaveURL("/alerts?status=paging");
  const row = page.getByRole("listitem").filter({ has: page.getByRole("link", { name }) });
  await expect(row.getByText("Paging", { exact: true })).toBeVisible();
  await page.goto("/");

  // Search finds it by its title, and the keyboard opens it.
  await box.fill(name);
  const results = page.getByRole("listbox", { name: "Search results" });
  await expect(results.getByRole("group", { name: "Alerts" }).getByRole("option")).toHaveText(new RegExp(name));
  await expectAccessible(page);
  await box.press("Enter");
  await expect(page).toHaveURL(`/alerts/${id}`);
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();

  // From any page, the shortcut comes back to the search: Cmd+K where the
  // browser says it runs on an Apple device, Ctrl+K elsewhere.
  const apple = await page.evaluate(() => /mac|iphone|ipad/i.test(navigator.userAgent));
  await page.keyboard.press(apple ? "Meta+k" : "Control+k");
  await expect(page).toHaveURL("/");
  await expect(box).toBeFocused();

  // What the configuration defines, and people. In a window too short to
  // show it, a result's place on its page is brought into view.
  const tall = page.viewportSize();
  await page.setViewportSize({ width: 1280, height: 360 });
  await box.fill("host-down");
  await expect(results.getByRole("group", { name: "Inhibition rules" }).getByRole("option", { name: /host-down/ })).toBeVisible();
  await box.press("Enter");
  await expect(page).toHaveURL("/routing#inhibition-host-down");
  await expect(page.getByRole("region", { name: "host-down" })).toBeInViewport();
  await expect(page.getByRole("heading", { level: 1, name: "Routing" })).not.toBeInViewport();
  await page.goto("/");
  await box.fill("discord");
  await expect(results.getByRole("group", { name: "Integrations" }).getByRole("option", { name: /discord/ })).toBeVisible();
  await box.press("Enter");
  await expect(page).toHaveURL("/integrations#integration-discord");
  await expect(page.locator("#integration-discord")).toBeInViewport();
  await expect(page.getByRole("heading", { level: 1, name: "Sources and integrations" })).not.toBeInViewport();
  if (tall !== null) {
    await page.setViewportSize(tall);
  }
  await page.goto("/");
  await box.fill("grace@");
  await expect(results.getByRole("group", { name: "People" }).getByRole("option", { name: /Grace Example/ })).toBeVisible();

  // Someone responds: nobody is being paged about it any more.
  await page.request.post(`/api/v1/alerts/${id}/acknowledge`, { headers: { Origin: "http://127.0.0.1:18080" } });
  await signOut(page);
});

test("the fire stands still for whoever asks for less motion", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await signIn(page, "grace");
  const canvas = page.locator("canvas.fire");
  await expect(canvas).toBeVisible();
  const frame = () => canvas.evaluate((element: HTMLCanvasElement) => element.toDataURL());
  const first = await frame();
  // Two frames apart, nothing has moved.
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  expect(await frame()).toBe(first);
  await signOut(page);
});
