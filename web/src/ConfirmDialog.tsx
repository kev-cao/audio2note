import { useEffect, useId, useRef, useState, type ReactNode } from "react";

/** Asks before something is deleted. Stays open, showing why, if it fails. */
export function ConfirmDialog({ title, action, onConfirm, onClose, children }: {
  title: string; action: string; onConfirm: () => Promise<void>; onClose: () => void; children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const cancel = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    ref.current?.showModal();
    cancel.current?.focus(); // so a stray Enter never deletes
  }, []);
  const confirm = async () => {
    setBusy(true);
    setError("");
    try {
      await onConfirm();
    } catch (e) {
      setError((e as Error).message);
      setBusy(false);
    }
  };
  return (
    <dialog ref={ref} aria-labelledby={id} onClose={onClose} onCancel={(e) => busy && e.preventDefault()}>
      <div className="stack">
        <h2 id={id}>{title}</h2>
        {children}
        {error && <p className="notice bad" role="alert">{error}</p>}
        <div className="actions">
          <button className="danger" onClick={confirm} disabled={busy}>{busy ? "Working…" : action}</button>
          <button ref={cancel} onClick={() => ref.current?.close()} disabled={busy}>Cancel</button>
        </div>
      </div>
    </dialog>
  );
}
