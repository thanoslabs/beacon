import { deliver, expect, expectAccessible, signIn, signOut, test, unique } from "./helpers";

test("an alert that a broader one inhibits says so, links to it, and pages once that one resolves", async ({ page, request }) => {
  const host = unique("host");
  const down = await deliver(request, { labels: { alertname: "E2EHostDown", host, severity: "critical" } });
  const disk = await deliver(request, { labels: { alertname: unique("DiskFull"), host, severity: "warning" } });

  await signIn(page, "grace");
  await page.goto(`/alerts/${disk}`);
  await expect(page.getByText("Inhibited", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "The alert E2EHostDown" })).toHaveAttribute("href", `/alerts/${down}`);
  const timeline = page.getByRole("region", { name: "Timeline" });
  await expect(timeline).toContainText("Held back by the alert E2EHostDown, which inhibits it");
  await expect(timeline).not.toContainText("Escalation step");
  await expectAccessible(page);

  // The host comes back, and the alert that still fires pages.
  await deliver(request, { status: "resolved", labels: { alertname: "E2EHostDown", host, severity: "critical" } });
  await expect(timeline).toContainText("Escalation step 1 of 2");
  await expect(page.getByText("Inhibited", { exact: true })).toHaveCount(0);
  await signOut(page);
});
