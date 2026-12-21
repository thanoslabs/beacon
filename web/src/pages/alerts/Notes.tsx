import { useId, useState, type SyntheticEvent } from "react";
import { ApiError } from "../../api/client";
import { Dialog, ErrorNotice, Loading, Time } from "../../app/ui";
import type { Alert } from "./text";
import { useNoteChanges, useNotes, usePurgeNote, type Note } from "./queries";

const providers: Record<string, string> = { slack: "Slack", discord: "Discord" };

/** Who wrote a note, as the page names them. */
export function authorName(note: Note): string {
  const name = note.author.name ?? "Someone";
  if (note.author.type === "api_token") {
    return `API token ${name}`;
  }
  const from = note.author.provider ? providers[note.author.provider] ?? note.author.provider : undefined;
  return from ? `${name}, from ${from}` : name;
}

/**
 * The notes about an alert and its group, and the form that adds one. A note
 * is typed by a person and shown as text. Its author may edit it, its author
 * and admins delete it, and admins purge it, as the API's actions say.
 */
export function NotesSection({ alert }: { alert: Alert }) {
  const notes = useNotes(alert.id);
  return (
    <section className="card" aria-labelledby="alert-notes">
      <div className="card-body stack-small">
        <h2 id="alert-notes">Notes</h2>
        {notes.isPending && <Loading label="Loading the notes" />}
        {notes.isError && notes.data === undefined && <ErrorNotice error={notes.error} onRetry={() => void notes.refetch()} />}
        {notes.data &&
          (notes.data.notes.length === 0 ? (
            <p className="muted">Nobody has written a note about this alert yet.</p>
          ) : (
            <ul className="notes">
              {notes.data.notes.map((note) => (
                <NoteEntry key={note.id} alert={alert} note={note} />
              ))}
            </ul>
          ))}
        <AddNote alert={alert} />
      </div>
    </section>
  );
}

function NoteEntry({ alert, note }: { alert: Alert; note: Note }) {
  const [editing, setEditing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [purging, setPurging] = useState(false);
  const author = authorName(note);
  return (
    <li className="note">
      <p className="hint">
        <strong className="note-author">{author}</strong> · <Time value={note.created_at} />
        {note.edited_at !== null && <> · edited <Time value={note.edited_at} /></>}
        {note.alert_id === null && " · about the whole group"}
      </p>
      {editing ? (
        <EditNote alert={alert} note={note} onDone={() => setEditing(false)} />
      ) : (
        <>
          <p className="note-body">{note.body}</p>
          {note.actions.length > 0 && (
            <div className="row">
              {note.actions.includes("edit") && (
                <button type="button" className="button button-quiet" onClick={() => setEditing(true)} aria-label={`Edit the note of ${author}`}>
                  Edit
                </button>
              )}
              {note.actions.includes("delete") && (
                <button type="button" className="button button-quiet" onClick={() => setDeleting(true)} aria-label={`Delete the note of ${author}`}>
                  Delete
                </button>
              )}
              {note.actions.includes("purge") && (
                <button type="button" className="button button-quiet" onClick={() => setPurging(true)} aria-label={`Purge the note of ${author}`}>
                  Purge
                </button>
              )}
            </div>
          )}
        </>
      )}
      {deleting && <DeleteNote alert={alert} note={note} onClose={() => setDeleting(false)} />}
      {purging && <PurgeNote id={note.id} text={note.body} onClose={() => setPurging(false)} />}
    </li>
  );
}

function AddNote({ alert }: { alert: Alert }) {
  const ids = { body: useId(), group: useId() };
  const [body, setBody] = useState("");
  const [onGroup, setOnGroup] = useState(false);
  const { add } = useNoteChanges(alert);
  const fault = add.error instanceof ApiError ? add.error.field : undefined;
  const submit = (event: SyntheticEvent) => {
    event.preventDefault();
    add.mutate(
      { body, onGroup },
      {
        onSuccess: () => {
          setBody("");
          setOnGroup(false);
        },
      },
    );
  };
  return (
    <form className="stack-small" onSubmit={submit}>
      <div className="field">
        <label htmlFor={ids.body}>Add a note</label>
        <textarea id={ids.body} className="input" rows={3} value={body} onChange={(event) => setBody(event.target.value)} aria-invalid={fault === "body"} />
        <p className="hint">Everyone who can see the alert reads it, here and in the messages about it.</p>
      </div>
      <label className="row" htmlFor={ids.group}>
        <input id={ids.group} type="checkbox" checked={onGroup} onChange={(event) => setOnGroup(event.target.checked)} />
        About the whole group, not only this alert
      </label>
      {add.isError && <ErrorNotice error={add.error} />}
      <div className="row">
        <button type="submit" className="button button-primary" disabled={add.isPending}>
          {add.isPending ? "Adding…" : "Add the note"}
        </button>
      </div>
    </form>
  );
}

function EditNote({ alert, note, onDone }: { alert: Alert; note: Note; onDone: () => void }) {
  const id = useId();
  const [body, setBody] = useState(note.body);
  const { edit } = useNoteChanges(alert);
  const fault = edit.error instanceof ApiError ? edit.error.field : undefined;
  const submit = (event: SyntheticEvent) => {
    event.preventDefault();
    edit.mutate({ id: note.id, body }, { onSuccess: onDone });
  };
  return (
    <form className="stack-small" onSubmit={submit}>
      <div className="field">
        <label htmlFor={id}>Note</label>
        <textarea id={id} className="input" rows={3} value={body} onChange={(event) => setBody(event.target.value)} aria-invalid={fault === "body"} />
      </div>
      {edit.isError && <ErrorNotice error={edit.error} />}
      <div className="row">
        <button type="submit" className="button button-primary" disabled={edit.isPending}>
          {edit.isPending ? "Saving…" : "Save the note"}
        </button>
        <button type="button" className="button" onClick={onDone}>
          Cancel
        </button>
      </div>
    </form>
  );
}

function DeleteNote({ alert, note, onClose }: { alert: Alert; note: Note; onClose: () => void }) {
  const { remove } = useNoteChanges(alert);
  return (
    <Dialog title="Delete this note?" onClose={onClose}>
      <p>It leaves this page and the messages about the alert. The timeline keeps who deleted it and its text, until an admin purges it.</p>
      <p className="note-body">{note.body}</p>
      {remove.isError && <ErrorNotice error={remove.error} />}
      <div className="row">
        <button type="button" className="button button-primary" disabled={remove.isPending} onClick={() => remove.mutate(note.id, { onSuccess: onClose })}>
          {remove.isPending ? "Deleting…" : "Delete the note"}
        </button>
        <button type="button" className="button" onClick={onClose}>
          Keep it
        </button>
      </div>
    </Dialog>
  );
}

/**
 * Asks before a purge, which erases a note and every earlier text of it
 * from the timeline too: for a secret that was pasted, or for abuse.
 */
export function PurgeNote({ id, text, onClose }: { id: string; text: string; onClose: () => void }) {
  const purge = usePurgeNote();
  return (
    <Dialog title="Purge this note?" onClose={onClose}>
      <p>Its text and every earlier text of it are erased, here and on the timeline, for good. The timeline records that you purged it.</p>
      <p className="note-body">{text}</p>
      {purge.isError && <ErrorNotice error={purge.error} />}
      <div className="row">
        <button type="button" className="button button-primary" disabled={purge.isPending} onClick={() => purge.mutate(id, { onSuccess: onClose })}>
          {purge.isPending ? "Purging…" : "Purge the note"}
        </button>
        <button type="button" className="button" onClick={onClose}>
          Keep it
        </button>
      </div>
    </Dialog>
  );
}
