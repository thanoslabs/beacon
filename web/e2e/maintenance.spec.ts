import { deliver, expect, expectAccessible, openMenu, signIn, signOut, test, unique } from "./helpers";

test("a maintenance window is created, keeps an alert quiet that is shown as in maintenance, and pages once it is ended", async ({ page, request }) => {
  const name = unique("Patching");
  const job = unique("job");
  const reason = `patching ${name}`;
  await deliver(request, { labels: { alertname: name, job, severity: "warning" } });

  await signIn(page, "grace");
  await openMenu(page);
  await page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: "Maintenance", exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Maintenance windows" })).toBeVisible();

  // The window of the files is shown, and is not the app's to end.
  const files = page.getByRole("list", { name: "Maintenance windows" }).getByRole("listitem").filter({ hasText: "nightly-reindex" });
  await expect(files).toContainText("Every day, at the same time of day in Europe/Berlin");
  await expect(files).toContainText("Managed in the configuration files");
  await expect(files.getByRole("button")).toHaveCount(0);
  await expectAccessible(page);

  await page.getByRole("link", { name: "New maintenance window" }).click();
  await expect(page).toHaveURL("/maintenance/new");
  const preview = page.getByRole("region", { name: "Open alerts this would keep quiet now" });
  await page.getByLabel("Label of matcher 1").fill("job");
  await page.getByLabel("Value of matcher 1").fill(job);
  await expect(preview).toContainText("1 open alert matches.");
  await page.getByLabel("Happens").selectOption("weekly");
  await expect(page.getByLabel("Time zone of the occurrences")).toBeVisible();
  await expectAccessible(page);
  await page.getByLabel("Happens").selectOption("");
  await page.getByLabel("For how long").selectOption("1h");
  await page.getByLabel("Why").fill(reason);
  await page.getByRole("button", { name: "Create the window" }).click();

  await expect(page).toHaveURL("/maintenance");
  const row = page.getByRole("list", { name: "Maintenance windows" }).getByRole("listitem").filter({ hasText: reason });
  await expect(row).toContainText("Active");
  await expect(row).toContainText(`job="${job}"`);
  await expect(row).toContainText("Created by Grace Example");

  // An alert that fires during the window is shown, marked, and pages nobody.
  // It has a name of its own, and so a group of its own.
  const quiet = await deliver(request, { labels: { alertname: `${name}-quiet`, job, severity: "warning" } });
  await page.goto(`/alerts/${quiet}`);
  await expect(page.getByText("In maintenance", { exact: true })).toBeVisible();
  await expect(page.getByText(/A maintenance window keeps this alert quiet/)).toContainText(reason);
  const timeline = page.getByRole("region", { name: "Timeline" });
  await expect(timeline).toContainText("Kept quiet by a maintenance window");
  await expect(timeline).not.toContainText("Escalation step");
  await expectAccessible(page);

  // Ending asks first; the alert that still fires then pages.
  await page.goto("/maintenance");
  await row.getByRole("button", { name: `End the maintenance window: ${reason}` }).click();
  const dialog = page.getByRole("dialog", { name: "End this maintenance window?" });
  await expectAccessible(page);
  await dialog.getByRole("button", { name: "End the window" }).click();
  await expect(row).toHaveCount(0);
  await page.getByLabel("Also show windows that have ended").check();
  await expect(row).toContainText("Ended");
  await expect(row.getByRole("button")).toHaveCount(0);

  await page.goto(`/alerts/${quiet}`);
  await expect(timeline).toContainText("Escalation step 1 of 2");
  await expect(page.getByText("In maintenance", { exact: true })).toHaveCount(0);
  await signOut(page);
});
