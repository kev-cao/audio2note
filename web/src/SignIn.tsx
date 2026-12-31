import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { api, onSignedOut } from "./api";

/** Shows the app only while signed in, and unmounts it (and its data) otherwise. */
export function Gate({ children }: { children: ReactNode }) {
  const [signedIn, setSignedIn] = useState<boolean | null>(null);
  useEffect(() => {
    onSignedOut(() => setSignedIn(false));
    // If the server can't be reached, let the app show its offline page.
    api.session().then((s) => setSignedIn(s.signedIn), () => setSignedIn(true));
  }, []);
  if (signedIn === null) return null;
  return signedIn ? children : <SignIn onDone={() => setSignedIn(true)} />;
}

function SignIn({ onDone }: { onDone: () => void }) {
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      await api.signIn(password);
      onDone();
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  };
  return (
    <>
      <header className="bar"><span className="brand">audio2note</span></header>
      <main className="message">
        <form className="stack sign-in" onSubmit={submit}>
          <h1>Sign in</h1>
          {/* Gives password managers a name to file the password under. */}
          <input type="text" name="username" autoComplete="username" value="audio2note" readOnly hidden />
          <div className="field">
            <label htmlFor="password">Password</label>
            <input id="password" name="password" type="password" autoComplete="current-password" autoFocus value={password} onChange={(e) => setPassword(e.target.value)} />
          </div>
          {error && <p className="notice bad" role="alert">{error}</p>}
          <button className="primary" disabled={busy || !password}>{busy ? "Signing in…" : "Sign in"}</button>
        </form>
      </main>
    </>
  );
}
