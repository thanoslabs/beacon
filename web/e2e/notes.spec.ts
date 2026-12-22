import { deliver, expect, expectAccessible, signIn, signOut, test, unique } from "./helpers";

test("a note is added, edited and deleted by its author, kept on the timeline, and purged by an admin", async ({ page, request }) => {
  await signIn(page, "grace");
  const name = unique("DiskFull");
  const id = await deliver(request, { labels: { alertname: name, host: "db1", severity: "warning" } });
  await page.goto(`/alerts/${id}`);
  const notes = page.getByRole("region", { name: "Notes" });
  await expect(notes).toContainText("Nobody has written a note");

  await notes.getByLabel("Add a note").fill("Rebooting db1.\n<b>Back</b> in ten minutes.");
  await notes.getByRole("button", { name: "Add the note" }).click();
  const entry = notes.getByRole("listitem");
  await expect(entry).toContainText("Grace Example");
  await expect(entry).toContainText("<b>Back</b> in ten minutes.");
  const timeline = page.getByRole("region", { name: "Timeline" });
  await expect(timeline).toContainText("Note by Grace Example");
  await expectAccessible(page);

  await entry.getByRole("button", { name: "Edit the note of Grace Example" }).click();
  await entry.getByLabel("Note").fill("Rebooted db1; watching it.");
  await entry.getByRole("button", { name: "Save the note" }).click();
  await expect(entry).toContainText("Rebooted db1; watching it.");
  await expect(entry).toContainText("edited");
  await expect(timeline).toContainText("Note edited by Grace Example");
  // The timeline keeps what the edit replaced.
  await expect(timeline).toContainText("Was: Rebooting db1.");
  await signOut(page);

  // An admin may not edit somebody else's note, but may delete and purge it.
  await signIn(page, "ada");
  await page.goto(`/alerts/${id}`);
  await expect(entry).toContainText("Rebooted db1; watching it.");
  await expect(entry.getByRole("button", { name: "Delete the note of Grace Example" })).toBeVisible();
  await expect(entry.getByRole("button", { name: "Purge the note of Grace Example" })).toBeVisible();
  await expect(entry.getByRole("button", { name: /^Edit/ })).toHaveCount(0);
  await signOut(page);

  await signIn(page, "grace");
  await page.goto(`/alerts/${id}`);
  await entry.getByRole("button", { name: "Delete the note of Grace Example" }).click();
  const dialog = page.getByRole("dialog", { name: "Delete this note?" });
  await expect(dialog).toBeVisible();
  await expectAccessible(page);
  await dialog.getByRole("button", { name: "Delete the note" }).click();
  await expect(notes).toContainText("Nobody has written a note");
  await expect(timeline).toContainText("Note deleted by Grace Example");
  await expect(timeline).toContainText("This note was deleted.");
  await expect(timeline).toContainText("Was: Rebooted db1; watching it.");
  await signOut(page);

  // The admin purges the deleted note from the timeline: every earlier text
  // goes.
  await signIn(page, "ada");
  await page.goto(`/alerts/${id}`);
  await timeline.getByRole("button", { name: "Purge the deleted note and its earlier texts" }).click();
  const purge = page.getByRole("dialog", { name: "Purge this note?" });
  await expect(purge).toBeVisible();
  await expectAccessible(page);
  await purge.getByRole("button", { name: "Purge the note" }).click();
  await expect(timeline).toContainText("Note purged by Ada Example");
  await expect(timeline).not.toContainText("watching it");
  await expect(timeline).not.toContainText("Rebooting db1");
  await signOut(page);
});
