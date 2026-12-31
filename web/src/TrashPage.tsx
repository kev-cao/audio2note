import { useCallback, useEffect, useState } from "react";
import { api, type TrashItem } from "./api";
import { ConfirmDialog } from "./ConfirmDialog";
import { day, recordingTitle, when } from "./format";
import { Icon } from "./Icon";

export function TrashPage({ onRestored }: { onRestored: () => void }) {
  const [items, setItems] = useState<TrashItem[] | null>(null);
  const [error, setError] = useState("");
  const [restoring, setRestoring] = useState("");
  const [deleting, setDeleting] = useState<TrashItem | null>(null);

  const load = useCallback(() => api.trash().then(setItems, (e) => setError(e.message)), []);
  useEffect(() => void load(), [load]);

  const remove = (id: string) => setItems((all) => all && all.filter((t) => t.id !== id));
  const restore = async (item: TrashItem) => {
    setRestoring(item.id);
    setError("");
    try {
      await api.restore(item.id);
      remove(item.id);
      onRestored();
    } catch (e) {
      setError((e as Error).message);
    }
    setRestoring("");
  };

  return (
    <main className="settings">
      <div className="stack">
        <a className="back always" href="#/"><Icon name="back" />Recordings</a>
        <div>
          <h1>Trash</h1>
          <p className="muted">This is Plaud’s trash, so it also has anything you deleted there.</p>
        </div>
        {error && <p className="notice bad" role="alert">{error}</p>}
        {!items && !error && <p className="muted">Loading trash…</p>}
        {items?.length === 0 && <p>The trash is empty.</p>}
        {items && items.length > 0 && (
          <ul className="lines trash">
            {items.map((t) => (
              <li key={t.id}>
                <div className="grow">
                  <strong>{title(t)}</strong>
                  <p className="muted">{contents(t)}. Deleted {lowerFirst(day(t.trashedAt))}.</p>
                </div>
                <div className="actions">
                  <button className="small" onClick={() => restore(t)} disabled={restoring !== ""}>{restoring === t.id ? "Restoring…" : "Restore"}</button>
                  <button className="small" onClick={() => setDeleting(t)} disabled={restoring !== ""}>Delete forever</button>
                </div>
              </li>
            ))}
          </ul>
        )}
      </div>
      {deleting && (
        <ConfirmDialog
          title={deleting.recordings.length > 1 ? `Delete ${deleting.recordings.length} recordings forever?` : "Delete forever?"}
          action="Delete forever"
          onConfirm={async () => { await api.deleteForever(deleting.id); remove(deleting.id); setDeleting(null); }}
          onClose={() => setDeleting(null)}
        >
          <p><strong>{title(deleting)}</strong></p>
          {deleting.recordings.length > 1 && <ul>{deleting.recordings.map((r) => <li key={r.id}>{recordingTitle(r)}, {when([r])}</li>)}</ul>}
          <p>This erases the audio from Plaud and any transcript saved here. It can’t be undone. Notes in your vault aren’t affected.</p>
        </ConfirmDialog>
      )}
    </main>
  );
}

const lowerFirst = (s: string) => (s === "Today" || s === "Yesterday" ? s.toLowerCase() : s);

/** Plaud wraps each recording in a folder, so one recording goes by its own name. */
const title = (t: TrashItem) => (t.recordings.length === 1 ? recordingTitle(t.recordings[0]) : t.name);

const contents = (t: TrashItem) =>
  t.recordings.length === 1 ? when(t.recordings) : t.recordings.length === 0 ? "Empty folder" : `Folder with ${t.recordings.length} recordings`;
