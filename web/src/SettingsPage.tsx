import { useEffect, useState, type FormEvent } from "react";
import { api, type Settings, type SettingsPatch, type Skill } from "./api";
import { Icon } from "./Icon";
import { SavedPrompts } from "./prompts";
import { SkillPicker } from "./SkillPicker";
import { Option } from "./StartPanel";

export function SettingsPage({ onTokenSaved, onDeleteAudio }: { onTokenSaved: () => void; onDeleteAudio: (on: boolean) => void }) {
  const [saved, setSaved] = useState<Settings | null>(null);
  const [form, setForm] = useState<Settings | null>(null);
  const [skills, setSkills] = useState<Skill[] | null>(null);
  const [error, setError] = useState("");

  useEffect(() => {
    api.settings().then((s) => { setSaved(s); setForm(s); }, (e) => setError(e.message));
    api.skills().then(setSkills, (e) => setError(e.message));
  }, []);

  const shared = {
    onChange: setForm,
    // Keep unsaved edits in the other form.
    onSaved: (s: Settings, keys: Key[]) => {
      setSaved(s);
      setForm((f) => ({ ...s, ...(f && Object.fromEntries(editable.filter((k) => !keys.includes(k)).map((k) => [k, f[k]]))) }));
    },
  };

  return (
    <main className="settings">
      <div className="stack">
        <a className="back always" href="#/"><Icon name="back" />Recordings</a>
        <h1>Settings</h1>
        {error && <p className="notice bad" role="alert">{error}</p>}
        {!form && !error && <p className="muted">Loading settings…</p>}
        {form && saved && (
          <>
            <TokenForm isSet={saved.plaudTokenSet} onSaved={(s) => { setSaved(s); onTokenSaved(); }} />
            <AudioForm on={saved.deleteAudio} onSaved={(s) => { shared.onSaved(s, []); onDeleteAudio(s.deleteAudio); }} />
            <NotesForm {...shared} form={form} saved={saved} />
          </>
        )}
        {form && <SavedPrompts />}
        {skills && (
          <section className="group">
            <h2>Claude skills</h2>
            <p className="muted">Skills Claude can use when it writes a note. Changes save right away and apply from the next summary.</p>
            {skills.length === 0
              ? <p>No skills found. Put skill folders in the server’s skills folder and they’ll show up here.</p>
              : <SkillPicker initial={skills} />}
          </section>
        )}
        {form && saved && <CommandLineForm {...shared} form={form} saved={saved} />}
        <section className="group">
          <h2>This device</h2>
          <p className="muted">You stay signed in here for 90 days. To sign out everywhere, change the password on the server.</p>
          <div className="actions"><button onClick={() => api.signOut().catch((e) => setError(e.message))}>Sign out</button></div>
        </section>
      </div>
    </main>
  );
}

function useSave(onSaved: (s: Settings) => void) {
  const [state, setState] = useState<"" | "saving" | "saved">("");
  const [error, setError] = useState("");
  const save = async (patch: SettingsPatch) => {
    setState("saving");
    setError("");
    try {
      onSaved(await api.saveSettings(patch));
      setState("saved");
      return true;
    } catch (e) {
      setError((e as Error).message);
      setState("");
      return false;
    }
  };
  return {
    save, busy: state === "saving", clear: () => setState(""),
    notice: error ? <p className="notice bad" role="alert">{error}</p> : state === "saved" ? <p className="notice" role="status">Saved.</p> : null,
  };
}

function TokenForm({ isSet, onSaved }: { isSet: boolean; onSaved: (s: Settings) => void }) {
  const [editing, setEditing] = useState(!isSet);
  const [token, setToken] = useState("");
  const { save, busy, notice } = useSave(onSaved);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (await save({ plaudToken: token })) {
      setToken("");
      setEditing(false);
    }
  };
  return (
    <form className="group" onSubmit={submit}>
      <h2>Plaud token</h2>
      {editing ? (
        <>
          <ol className="muted">
            <li>Open <a href="https://web.plaud.ai" target="_blank" rel="noreferrer">web.plaud.ai</a> and sign in.</li>
            <li>Open your browser’s developer tools and find the site’s local storage.</li>
            <li>Find <code>pld_session.tokens</code> and copy the value of its <code>token</code> field.</li>
          </ol>
          <div className="field">
            <label htmlFor="token">New token</label>
            <input id="token" type="password" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} />
          </div>
          {notice}
          <div className="actions">
            <button className="primary" disabled={busy || !token.trim()}>{busy ? "Checking with Plaud…" : "Save token"}</button>
            {isSet && <button type="button" onClick={() => { setEditing(false); setToken(""); }}>Cancel</button>}
          </div>
        </>
      ) : (
        <>
          <div className="secret"><span aria-label="Saved, hidden">*****</span><button type="button" onClick={() => setEditing(true)}>Replace</button></div>
          {notice}
        </>
      )}
    </form>
  );
}

function AudioForm({ on, onSaved }: { on: boolean; onSaved: (s: Settings) => void }) {
  const { save, busy, notice } = useSave(onSaved);
  return (
    <section className="group">
      <h2>Audio in Plaud</h2>
      <Option
        label="Delete audio after transcribing"
        hint="Starts every new note with “Delete the audio from Plaud” ticked. You can untick it for one you want to keep. Recordings you’ve already transcribed each have a “Delete audio” button."
        checked={on} disabled={busy} onChange={(v) => void save({ deleteAudio: v })}
      />
      {notice}
    </section>
  );
}

const editable = ["obsidianVault", "basePrompt", "claudeModel", "defaultTranscriber", "defaultSummarizer"] as const;
type Key = (typeof editable)[number];

interface FormProps {
  form: Settings;
  saved: Settings;
  onChange: (s: Settings) => void;
  onSaved: (s: Settings, keys: Key[]) => void;
}

/** Field and save handling for a form that edits some of the settings. */
function useSettingsForm({ form, saved, onChange, onSaved }: FormProps, keys: Key[]) {
  const { save, busy, clear, notice } = useSave((s) => onSaved(s, keys));
  const patch: SettingsPatch = Object.fromEntries(keys.filter((k) => form[k] !== saved[k]).map((k) => [k, form[k]]));
  return {
    set: (key: Key) => (e: { target: { value: string } }) => {
      clear();
      onChange({ ...form, [key]: e.target.value });
    },
    submit: (e: FormEvent) => {
      e.preventDefault();
      void save(patch);
    },
    footer: (
      <>
        {notice}
        <div className="actions"><button className="primary" disabled={busy || Object.keys(patch).length === 0}>{busy ? "Saving…" : "Save changes"}</button></div>
      </>
    ),
  };
}

function NotesForm(props: FormProps) {
  const { set, submit, footer } = useSettingsForm(props, ["obsidianVault", "basePrompt", "claudeModel"]);
  return (
    <form className="group" onSubmit={submit}>
      <h2>Notes</h2>
      <div className="field">
        <label htmlFor="vault">Obsidian vault</label>
        <input id="vault" type="text" value={props.form.obsidianVault} onChange={set("obsidianVault")} />
        <span className="muted">A folder on the server. It can only use the vault it was set up with, so moving to another one also means changing VAULT_PATH in deploy/api/.env.</span>
      </div>
      <div className="field">
        <label htmlFor="prompt">Summary instructions</label>
        <textarea id="prompt" rows={5} value={props.form.basePrompt} onChange={set("basePrompt")} />
        <span className="muted">Claude gets this for every note. <code>{"{{transcript}}"}</code> stands for the transcript file. Leave it empty to go back to the default.</span>
      </div>
      <div className="field">
        <label htmlFor="model">Claude model</label>
        <select id="model" value={props.form.claudeModel} onChange={set("claudeModel")}>
          <option value="">Default (chosen by Claude Code)</option>
          <option value="sonnet">Sonnet</option>
          <option value="opus">Opus</option>
          <option value="haiku">Haiku</option>
        </select>
        <span className="muted">Used for every new summary. Opus is the most capable but slower, and uses more of your Claude allowance. Haiku is the fastest and lightest.</span>
      </div>
      {footer}
    </form>
  );
}

function CommandLineForm(props: FormProps) {
  const { set, submit, footer } = useSettingsForm(props, ["defaultTranscriber", "defaultSummarizer"]);
  return (
    <form className="group" onSubmit={submit}>
      <h2>Command line defaults</h2>
      <p className="muted">These only affect the audio2note command. The web app always uses MacWhisper and Claude.</p>
      <div className="pair">
        <Select id="transcriber" label="Transcriber" value={props.form.defaultTranscriber} options={props.form.transcribers} onChange={set("defaultTranscriber")} />
        <Select id="summarizer" label="Summarizer" value={props.form.defaultSummarizer} options={props.form.summarizers} onChange={set("defaultSummarizer")} />
      </div>
      {footer}
    </form>
  );
}

function Select({ id, label, value, options, onChange }: {
  id: string; label: string; value: string; options: string[]; onChange: (e: { target: { value: string } }) => void;
}) {
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <select id={id} value={value} onChange={onChange}>{options.map((o) => <option key={o}>{o}</option>)}</select>
    </div>
  );
}
