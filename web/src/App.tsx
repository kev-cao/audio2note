import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { api, ApiError, watch, type Job, type Prompt, type RecordingItem, type Status } from "./api";
import { applyJob, audioDeleted, groupByDay, length, recordingTitle, time } from "./format";
import { Icon, type IconName } from "./Icon";
import { JobPanel } from "./JobPanel";
import { SettingsPage } from "./SettingsPage";
import { PromptsContext } from "./prompts";
import { StartPanel } from "./StartPanel";
import { TrashPage } from "./TrashPage";

/** The page lives in the URL hash, so Back and links work: #/r/<id>, #/select, #/select/options, #/trash, #/settings. */
function useRoute(): string[] {
  const read = () => location.hash.replace(/^#\/?/, "").split("/").map(decodeURIComponent);
  const [route, setRoute] = useState(read);
  useEffect(() => {
    const onChange = () => setRoute(read());
    addEventListener("hashchange", onChange);
    return () => removeEventListener("hashchange", onChange);
  }, []);
  return route;
}

/** On a phone the whole page scrolls, so returning to the list restores its place
 *  and anything else opens at the top. */
function usePageScroll(onList: boolean, key: string) {
  const place = useRef(0);
  useLayoutEffect(() => {
    history.scrollRestoration = "manual";
    scrollTo(0, onList ? place.current : 0);
    if (!onList) return;
    const remember = () => { place.current = scrollY; };
    addEventListener("scroll", remember, { passive: true });
    return () => removeEventListener("scroll", remember);
  }, [onList, key]);
}

export function App() {
  const [page, id] = useRoute();
  const [recordings, setRecordings] = useState<RecordingItem[] | null>(null);
  const [cursor, setCursor] = useState("");
  const [query, setQuery] = useState("");
  const [error, setError] = useState<ApiError | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [status, setStatus] = useState<Status | null>(null);
  const [prompts, setPrompts] = useState<Prompt[]>([]);
  const [picked, setPicked] = useState<string[]>([]);
  const [deleteByDefault, setDeleteByDefault] = useState(false);
  const latest = useRef(0); // ignores answers to superseded searches

  const load = useCallback(async (q: string) => {
    const request = ++latest.current;
    try {
      const res = await api.recordings("", q);
      if (request !== latest.current) return;
      setRecordings(res.items);
      setCursor(res.nextCursor);
      setDeleteByDefault(res.deleteAudio);
      setError(null);
    } catch (e) {
      if (request === latest.current) setError(e as ApiError);
    }
    api.status().then(setStatus, () => setStatus(null));
    api.prompts().then(setPrompts, () => {}); // the picker just stays hidden
  }, []);

  const onJob = useCallback((job: Job) => {
    setRecordings((r) => r && applyJob(r, job));
    // A summary that just ended may have shown that Claude's token stopped working.
    if (job.state === "done" || job.state === "failed") api.status().then(setStatus, () => {});
  }, []);

  const onTrashed = useCallback((ids: string[]) => {
    setRecordings((r) => r && r.filter((x) => !ids.includes(x.id)));
    setPicked((p) => p.filter((x) => !ids.includes(x)));
  }, []);

  useEffect(() => {
    const timer = setTimeout(() => void load(query), query ? 300 : 0);
    return () => clearTimeout(timer);
  }, [query, load]);

  // Reload on reconnect, since updates sent while disconnected are lost.
  const current = useRef(query);
  current.current = query;
  useEffect(() => {
    let first = true;
    return watch({
      onJob,
      onTrashed,
      onRestored: () => void load(current.current),
      onOpen: () => {
        if (!first) void load(current.current);
        first = false;
      },
    });
  }, [onJob, onTrashed, load]);

  const loadMore = async () => {
    setLoadingMore(true);
    try {
      const res = await api.recordings(cursor, "");
      setRecordings((r) => [...(r ?? []), ...res.items]);
      setCursor(res.nextCursor);
    } catch (e) {
      setError(e as ApiError);
    } finally {
      setLoadingMore(false);
    }
  };

  const retry = () => void load(query);
  const selecting = page === "select";
  const onList = page === "" || (selecting && !id); // what a phone shows
  usePageScroll(onList, `${page}/${id}`);
  const chosen = selecting
    ? (recordings ?? []).filter((r) => picked.includes(r.id) && !audioDeleted(r.job, r.id)).sort((a, b) => a.recordedAt.localeCompare(b.recordedAt))
    : [];
  const open = page === "r" ? recordings?.find((r) => r.id === id) : undefined;
  // With nothing chosen, a wide screen shows the newest recording. A phone shows the list.
  const shown = open ?? (page === "" ? recordings?.[0] : undefined);

  const started = (job: Job) => {
    onJob(job);
    setPicked([]);
    location.hash = `#/r/${encodeURIComponent(job.recordings[0].id)}`;
  };

  const trashed = (ids: string[]) => {
    onTrashed(ids);
    location.hash = "#/";
  };

  let body: ReactNode;
  if (page === "settings" && error?.code !== "offline") {
    body = <SettingsPage onTokenSaved={retry} onDeleteAudio={setDeleteByDefault} />;
  } else if (page === "trash" && !error) {
    body = <TrashPage onRestored={retry} />;
  } else if (error?.code === "offline") {
    body = (
      <Message title="Can’t reach the server" text="Your recordings are safe in Plaud. Nothing can be transcribed until it’s back.">
        <h2>Things to check</h2>
        <ul>
          <li>After a restart, the Mac it runs on waits at the login screen until you sign in.</li>
          <li>Docker Desktop needs to be running.</li>
        </ul>
        <button className="primary" onClick={retry}><Icon name="refresh" />Try again</button>
      </Message>
    );
  } else if (error?.code === "plaud_auth") {
    body = (
      <Message title="Plaud needs a new token" text="The saved one no longer works, so your recordings can’t be listed. Finished notes are still in your vault.">
        <a className="button primary" href="#/settings">Update the token</a>
      </Message>
    );
  } else if (error && !recordings) {
    body = (
      <Message title="Couldn’t load your recordings" text={error.message}>
        <button className="primary" onClick={retry}><Icon name="refresh" />Try again</button>
      </Message>
    );
  } else {
    body = (
      <div className={`panes ${onList ? "" : "detail-open"}`}>
        <nav aria-label="Recordings">
          <div className="tools">
            <input type="search" aria-label="Search recordings" placeholder="Search recordings" value={query} onChange={(e) => setQuery(e.target.value)} />
            {selecting
              ? <a className="button" href="#/" onClick={() => setPicked([])}>Cancel</a>
              : <a className="button" href="#/select">Select</a>}
          </div>
          {error && <p className="notice bad" role="alert">{error.message}</p>}
          {!recordings && <p className="empty">Loading recordings…</p>}
          {recordings?.length === 0 && <p className="empty">{query ? "No recordings match that search." : "No recordings in Plaud yet."}</p>}
          <List
            recordings={recordings ?? []}
            current={selecting ? undefined : shown?.id}
            picked={selecting ? picked : undefined}
            onPick={(rid) => setPicked((p) => (p.includes(rid) ? p.filter((x) => x !== rid) : [...p, rid]))}
          />
          {cursor && !query && (
            <div className="more"><button onClick={loadMore} disabled={loadingMore}>{loadingMore ? "Loading…" : "Load older recordings"}</button></div>
          )}
          {chosen.length > 0 && (
            <div className="continue"><a className="button primary" href="#/select/options">Continue with {chosen.length} {chosen.length === 1 ? "recording" : "recordings"}</a></div>
          )}
        </nav>
        {/* Keyed so each recording opens scrolled to the top. */}
        <main key={selecting ? "select" : shown?.id}>
          <a className="back" href={selecting ? "#/select" : "#/"}><Icon name="back" />Recordings</a>
          {selecting ? (
            chosen.length ? <StartPanel key="select" recordings={chosen} deleteByDefault={deleteByDefault} onStarted={started} onTrashed={trashed} />
              : <p className="empty">Choose the recordings to combine into one note.</p>
          ) : shown?.job ? (
            <JobPanel key={shown.job.id} job={shown.job} onJob={onJob} onTrashed={trashed} />
          ) : shown ? (
            <StartPanel key={shown.id} recordings={[shown]} deleteByDefault={deleteByDefault} onStarted={started} onTrashed={trashed} />
          ) : recordings && page === "r" ? (
            <p className="empty">That recording isn’t in the list. Load older recordings or search for it.</p>
          ) : null}
        </main>
      </div>
    );
  }

  return (
    <PromptsContext.Provider value={{ prompts, setPrompts }}>
      <header className="bar">
        <a href="#/" className="brand">audio2note</a>
        <Health status={status} offline={error?.code === "offline"} />
        <div className="places">
          <a href="#/trash" aria-label="Trash" title="Trash"><Icon name="trash" size={22} /></a>
          <a href="#/settings" aria-label="Settings" title="Settings"><Icon name="settings" size={22} /></a>
        </div>
      </header>
      {status && error?.code !== "offline" && <ClaudeTokenNotice status={status} />}
      {body}
    </PromptsContext.Provider>
  );
}

function Health({ status, offline }: { status: Status | null; offline: boolean }) {
  const [text, detail] = offline ? ["Server not responding", ""]
    : !status ? ["Connecting…", ""]
    : status.runner ? ["MacWhisper not responding", status.runner]
    : status.vault ? ["Vault not available", status.vault]
    : status.claudeRejected ? ["Claude unavailable", ""]
    : status.claude ? ["Claude unavailable", status.claude]
    : ["Server connected", ""];
  const ok = text === "Server connected";
  return <span className="health" title={detail}>{(ok || status || offline) && <Icon name={ok ? "check" : "warn"} size={16} />}{text}</span>;
}

/** Shown on every page while Claude's token is rejected or nearly a year old. */
function ClaudeTokenNotice({ status }: { status: Status }) {
  const rejected = status.claudeRejected;
  if (!rejected && !status.claudeExpiring) return null;
  const added = new Date(status.claudeTokenAdded).toLocaleDateString(undefined, { dateStyle: "long" });
  return (
    <section className={`alert ${rejected ? "bad" : ""}`} role={rejected ? "alert" : "status"}>
      {rejected
        ? <p><strong>Claude needs a new token.</strong> It rejected the saved one, so new notes can’t be written. Transcripts are still saved.</p>
        : <p><strong>Claude’s token expires soon.</strong> Tokens last about a year, and this one was added on {added}.</p>}
      <details>
        <summary>How to replace it</summary>
        <ol>
          <li>On the server, run <code>claude setup-token</code> and copy the token.</li>
          <li>Save it as <code>CLAUDE_CODE_OAUTH_TOKEN</code> in <code>deploy/api/.env</code>.</li>
          <li>Run <code>docker compose -f deploy/api/docker-compose.yml up -d</code>.</li>
          {rejected && <li>Open each recording that failed and try the summary again.</li>}
        </ol>
      </details>
    </section>
  );
}

function Message({ title, text, children }: { title: string; text: string; children: ReactNode }) {
  return (
    <main className="message">
      <div className="stack">
        <div><h1>{title}</h1><p className="muted">{text}</p></div>
        {children}
      </div>
    </main>
  );
}

const badges: Record<Job["state"], [IconName, string, string] | null> = {
  queued: ["clock", "Waiting", "run"],
  downloading: ["clock", "Downloading", "run"],
  transcribing: ["clock", "Transcribing", "run"],
  summarizing: ["clock", "Summarizing", "run"],
  awaiting_speakers: ["user", "Name speakers", "you"],
  done: ["check", "Note ready", "ok"],
  failed: ["warn", "Failed", "bad"],
  cancelled: null,
};

function List({ recordings, current, picked, onPick }: {
  recordings: RecordingItem[];
  current?: string;
  picked?: string[];
  onPick: (id: string) => void;
}) {
  const longest = Math.max(1, ...recordings.map((r) => r.durationMs));
  return groupByDay(recordings).map(([label, rows]) => (
    <section key={label + rows[0].id}>
      <h2 className="day">{label}</h2>
      {rows.map((r) => {
        const noAudio = audioDeleted(r.job, r.id);
        const badge = r.job && badges[r.job.state];
        const inner = (
          <span className="row-body">
            <span className="row-top">
              <span className="row-title" title={recordingTitle(r)}>{recordingTitle(r)}</span>
              {badge && <span className={`badge ${badge[2]}`}><Icon name={badge[0]} size={16} />{badge[1]}</span>}
            </span>
            <span className="row-meta">
              <span className="row-time">{time(r.recordedAt)}</span>
              <span className="track" aria-hidden="true"><span style={{ width: `${(r.durationMs / longest) * 100}%` }} /></span>
              {noAudio && <span className="row-note" role="img" aria-label="Audio deleted" title="Audio deleted from Plaud"><Icon name="noAudio" size={16} /></span>}
              <span className="row-length">{length(r.durationMs)}</span>
            </span>
          </span>
        );
        return picked ? (
          <label key={r.id} className={`row ${noAudio ? "off" : picked.includes(r.id) ? "on" : ""}`}>
            <input type="checkbox" checked={!noAudio && picked.includes(r.id)} disabled={noAudio} onChange={() => onPick(r.id)} />
            {inner}
          </label>
        ) : (
          <a key={r.id} className={`row ${r.id === current ? "on" : ""}`} aria-current={r.id === current || undefined} href={`#/r/${encodeURIComponent(r.id)}`}>
            {inner}
          </a>
        );
      })}
    </section>
  ));
}
