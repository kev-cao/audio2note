import { useState } from "react";
import { api, type Job, type Recording } from "./api";
import { ConfirmDialog } from "./ConfirmDialog";
import { Option } from "./StartPanel";

/** Moves recordings to the trash, along with the note a finished job made from them if asked. */
export function DeleteButton({ recordings, job, onTrashed }: { recordings: Recording[]; job?: Job; onTrashed: (ids: string[]) => void }) {
  const [open, setOpen] = useState(false);
  const [withNote, setWithNote] = useState(false);
  const many = recordings.length > 1;
  const trash = async () => {
    const ids = recordings.map((r) => r.id);
    const { noteKept } = await api.trashRecordings(ids, withNote ? job?.id : undefined);
    onTrashed(ids);
    // The dialog is gone by now, along with the recording.
    if (noteKept) alert("The recording is in the trash, but its note couldn’t be deleted. You can delete it in Obsidian.");
  };
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>Delete</button>
      {open && (
        <ConfirmDialog title={many ? `Delete these ${recordings.length} recordings?` : "Delete this recording?"} action="Move to trash" onConfirm={trash} onClose={() => setOpen(false)}>
          <p>{many ? "They move" : "It moves"} to the trash here and in Plaud. You can restore {many ? "them" : "it"} from there.</p>
          {job?.state === "done" && (
            <Option label="Delete the note too" hint="Deletes it from your vault for good. Restoring the recording won’t bring it back." checked={withNote} onChange={setWithNote} />
          )}
        </ConfirmDialog>
      )}
    </>
  );
}
