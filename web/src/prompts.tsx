import { createContext, useContext, useState } from "react";
import { api, type Prompt } from "./api";

/** The saved prompts, loaded once by App and shared by every screen. */
export const PromptsContext = createContext<{ prompts: Prompt[]; setPrompts: (p: Prompt[]) => void }>({
  prompts: [], setPrompts: () => {},
});

/** Loads a saved prompt into the box without losing anything typed there. */
export function loadPrompt(current: string, chosen: string, saved: Prompt[]): string {
  const text = current.trim();
  // An untouched saved prompt is swapped; anything else is kept and added to.
  if (!text || saved.some((p) => p.text === text)) return chosen;
  return `${text}\n\n${chosen}`;
}

/**
 * The one way to give a note extra instructions, used wherever a summary can
 * be started. It can sit inside a form, so it holds no form of its own.
 */
export function ExtraInstructions({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const { prompts, setPrompts } = useContext(PromptsContext);
  const [name, setName] = useState<string | null>(null); // null until saving starts
  const [error, setError] = useState("");
  const text = value.trim();
  const isSaved = prompts.some((p) => p.text === text);

  const save = async () => {
    try {
      setPrompts(await api.savePrompt({ name: name ?? "", text }));
      setName(null);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  };

  return (
    <div className="field">
      <label htmlFor="extra">Extra instructions <span className="muted">(optional)</span></label>
      {prompts.length > 0 && (
        <select aria-label="Add a saved prompt" value="" onChange={(e) => onChange(loadPrompt(value, prompts.find((p) => p.id === e.target.value)!.text, prompts))}>
          <option value="" disabled>Add a saved prompt…</option>
          {prompts.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
      )}
      <textarea id="extra" rows={4} placeholder="For example: focus on decisions and action items" value={value} onChange={(e) => onChange(e.target.value)} />
      {text && !isSaved && name === null && (
        <button type="button" className="link" onClick={() => setName("")}>Save as a prompt</button>
      )}
      {text && !isSaved && name !== null && (
        <div className="save-as">
          <input
            type="text" aria-label="Prompt name" placeholder="Prompt name" autoFocus value={name}
            onChange={(e) => setName(e.target.value)}
            onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); if (name.trim()) void save(); } }}
          />
          <button type="button" disabled={!name.trim()} onClick={save}>Save</button>
          <button type="button" onClick={() => { setName(null); setError(""); }}>Cancel</button>
        </div>
      )}
      {error && <p className="notice bad" role="alert">{error}</p>}
    </div>
  );
}

/** The Settings section for managing saved prompts. */
export function SavedPrompts() {
  const { prompts } = useContext(PromptsContext);
  const [editing, setEditing] = useState<string | null>(null); // a prompt id, or "new"
  const close = () => setEditing(null);
  return (
    <section className="group">
      <h2>Saved prompts</h2>
      <p className="muted">Extra instructions you use often. Add one to a note when you start it, then edit it there if you need to.</p>
      {prompts.length > 0 && (
        <ul className="lines">
          {prompts.map((p) => (
            <li key={p.id}>
              {editing === p.id ? <PromptForm prompt={p} onClose={close} /> : (
                <>
                  <span className="grow"><strong>{p.name}</strong><span className="muted clamp">{p.text}</span></span>
                  <button className="small" aria-label={`Edit ${p.name}`} onClick={() => setEditing(p.id)}>Edit</button>
                </>
              )}
            </li>
          ))}
        </ul>
      )}
      {editing === "new" ? <PromptForm onClose={close} /> : (
        <div className="actions"><button onClick={() => setEditing("new")}>Add a prompt</button></div>
      )}
    </section>
  );
}

function PromptForm({ prompt, onClose }: { prompt?: Prompt; onClose: () => void }) {
  const { setPrompts } = useContext(PromptsContext);
  const [name, setName] = useState(prompt?.name ?? "");
  const [text, setText] = useState(prompt?.text ?? "");
  const [error, setError] = useState("");
  const run = async (action: Promise<Prompt[]>) => {
    try {
      setPrompts(await action);
      onClose();
    } catch (e) {
      setError((e as Error).message);
    }
  };
  return (
    <form className="panel" onSubmit={(e) => { e.preventDefault(); void run(api.savePrompt({ id: prompt?.id, name, text })); }}>
      <div className="field"><label htmlFor="prompt-name">Name</label><input id="prompt-name" type="text" autoFocus value={name} onChange={(e) => setName(e.target.value)} /></div>
      <div className="field"><label htmlFor="prompt-text">Instructions</label><textarea id="prompt-text" rows={4} value={text} onChange={(e) => setText(e.target.value)} /></div>
      {error && <p className="notice bad" role="alert">{error}</p>}
      <div className="actions">
        <button className="primary" disabled={!name.trim() || !text.trim()}>Save prompt</button>
        <button type="button" onClick={onClose}>Cancel</button>
        {prompt && <button type="button" onClick={() => confirm(`Delete “${prompt.name}”?`) && run(api.deletePrompt(prompt.id))}>Delete</button>}
      </div>
    </form>
  );
}
