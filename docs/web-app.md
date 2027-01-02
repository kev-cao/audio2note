# Web app

Pick a Plaud recording in the browser and get a note in your Obsidian vault.

```
browser ──► your Caddy ──► audio2note-web (web app, adds the API token)
                                 │ LAN
                                 ▼
            Mac: audio2note-api container (job queue, Plaud, Claude, vault)
                                 │ host.docker.internal
                                 ▼
                      audio2note runner (native) ──► mw ──► MacWhisper
```

The runner exists because MacWhisper can't run in a container. It listens on localhost only and does nothing but transcribe.

## Set up the API (on a Mac)

You need MacWhisper with its `mw` command, Go, Docker Desktop and an `audio2note config` that already works (`~/.audio2note/config.json` with the vault and Plaud token).

1. Install the runner. It starts at login:

   ```sh
   deploy/api/install-runner.sh
   ```

2. Create `deploy/api/.env` from `.env.example` and fill in:
   - `AUDIO2NOTE_API_TOKEN`: run `openssl rand -hex 32`
   - `AUDIO2NOTE_PASSWORD`: what you type to sign in, at least 8 characters
   - `CLAUDE_CODE_OAUTH_TOKEN`: run `claude setup-token`
   - `VAULT_PATH`: the same path as `obsidianVault` in the config

3. Start the API:

   ```sh
   docker compose -f deploy/api/docker-compose.yml up -d --build
   ```

4. Keep it available:
   - Stop the Mac from sleeping and have it start after a power cut: `sudo pmset -a sleep 0 autorestart 1`
   - Set Docker Desktop and MacWhisper to open at login.
   - Give the Mac a fixed address in your router.

With FileVault on, someone has to sign in after every restart before any of this runs.

## Set up the web app (on any Docker host)

1. Create `deploy/web/.env` from `.env.example` with the Mac's address and the same `AUDIO2NOTE_API_TOKEN`.

2. Start the web app. It joins the existing `proxy-net` network:

   ```sh
   docker compose -f deploy/web/docker-compose.yml up -d --build
   ```

3. Add the site to the main Caddyfile:

   ```caddyfile
   audio2note.nas.kevincao.dev {
       reverse_proxy audio2note-web:8080
   }
   ```

Open the address over HTTPS (your Caddy provides it) and sign in with the password.

## Who can get in

- Nothing is shown or changed without signing in. A device stays signed in for 90 days, or until you sign out in Settings.
- The password lives only in `deploy/api/.env` on the Mac. To change it, edit that file and run the `docker compose` command again; every device is signed out.
- The API checks the login, so the token in `deploy/web/.env` isn't enough to read anything.
- Someone with admin rights on the web app's host could still alter the web app itself or watch its traffic, which goes to the Mac over plain HTTP on the LAN.

## When the Claude token expires

Tokens from `claude setup-token` last about a year. The web app warns you 30 days ahead, counting from when the server first saw the token, so use a new token as soon as you create it. It also shows a notice if Claude rejects the token during a summary. Transcripts are kept, so nothing needs transcribing again:

1. On the Mac, run `claude setup-token` and put the new token in `deploy/api/.env`.
2. Run `docker compose -f deploy/api/docker-compose.yml up -d`.
3. Open each recording that failed and try the summary again.

## Claude model

Choose Sonnet, Opus or Haiku for new summaries under Settings. Each name means the newest version Claude Code knows, so rebuild the API now and then to stay current. The `audio2note` command isn't affected.

## Skills

Put each skill in its own folder (with a `SKILL.md`) inside `deploy/api/skills`, or point `SKILLS_PATH` at another folder and restart the API. Skills start off. Choose the ones Claude should use in the web app under Settings.

- Use real folders. Links that lead outside the skills folder don't work in the container.
- Claude can't run commands or use the web while summarizing, because a transcript is untrusted text. Skills that need either won't fully work.

## Deleting

Delete moves a recording to Plaud's trash, after asking. The Trash page, next to Settings, lists everything in there, including what you deleted in Plaud itself.

- **Restore** puts the recording back, with its transcript.
- **Delete forever** erases the recording from Plaud and its transcript and history from the server. It can't be undone.

Notes in your vault are kept unless you tick "Delete the note too", which deletes the file for good right away. Restoring the recording doesn't bring that note back, but "Summarize again" writes a new one from the transcript. If you empty the trash in Plaud instead, the recordings' transcripts stay on the server.

### Deleting only the audio

To leave nothing in Plaud but keep the transcript and note, delete just the audio. This skips the trash and can't be undone.

- **For new notes**, tick "Delete the audio from Plaud" before starting. "Delete audio after transcribing" in Settings ticks it for you every time. The audio goes as soon as the transcript is saved, before the summary.
- **For existing ones**, open the recording and choose "Delete audio".

The recording stays in the list, marked with a crossed-out speaker. You can still summarize it again, but not transcribe it. Deleting it after that erases its transcript straight away, since there is nothing left in Plaud to restore.

Audio isn't deleted automatically when no speech was found, because the transcription may have failed. If Plaud refuses a delete, the note is still written and the recording says that its audio may still be there.

## Updating

Pull, then rerun steps 1 and 3 of the API setup and step 2 of the web app setup.

## API

Every request except `/healthz` needs `Authorization: Bearer <token>`, and all but `/v1/session` also need the cookie from signing in. Requests that change something must send JSON.

| Endpoint | Purpose |
| --- | --- |
| `GET`, `POST`, `DELETE /v1/session` | Check whether you are signed in, sign in with `password`, or sign out |
| `GET /v1/status` | Problems with the runner, Claude or the vault (empty means fine), and whether Claude's token was rejected or is about to expire |
| `GET /v1/recordings?cursor=&q=` | A page of recordings, or every match for `q`. Includes ones whose audio was deleted from Plaud |
| `DELETE /v1/recordings` | Move `recordingIds` to Plaud's trash. `deleteNoteOf` names a job whose note is permanently deleted from the vault |
| `GET /v1/trash` | What is in Plaud's trash |
| `POST /v1/trash/{id}/restore`, `DELETE /v1/trash/{id}` | Restore an item, or delete it permanently |
| `GET /v1/jobs`, `POST /v1/jobs` | List jobs, or start one from `recordingIds`, `reviewSpeakers`, `renameInPlaud`, `deleteAudio`, `extraPrompt` |
| `GET /v1/jobs/{id}` | One job |
| `POST /v1/jobs/{id}/cancel`, `/retry` | Stop a job, or run it again from the saved transcript, optionally with a new `extraPrompt` |
| `DELETE /v1/jobs/{id}/audio` | Permanently delete a finished job's recordings from Plaud, keeping the job |
| `GET`, `PUT /v1/jobs/{id}/speakers` | Read speakers and quotes, or name them and continue |
| `GET /v1/jobs/{id}/note`, `/transcript` | Read the results |
| `GET /v1/events` | Live updates to jobs and the trash (server-sent events) |
| `GET`, `PATCH /v1/config` | Read or change settings. The Plaud token can be set but is never returned |
| `GET`, `POST /v1/prompts`, `PUT`, `DELETE /v1/prompts/{id}` | Saved prompts to reuse as extra instructions |
| `GET`, `PUT /v1/skills` | List skills, or choose which are on (`enabled`) |

## Development

```sh
go run . runner
AUDIO2NOTE_API_TOKEN=dev-token-0123456789 AUDIO2NOTE_PASSWORD=dev-password go run . serve --data-dir /tmp/a2n --runner-url http://127.0.0.1:8485
cd web && npm ci && AUDIO2NOTE_API_TOKEN=dev-token-0123456789 npm run dev
```

To try changes to the web app against the API that is already running, without deploying, run this on the Mac and open <http://localhost:5173> in Chrome:

```sh
(cd web && npm ci && set -a && . ../deploy/api/.env && set +a && npm run dev)
```

Either way, this uses your real config, so jobs write to your vault. `AUDIO2NOTE_PLAUD_URL` points the Plaud client at a stand-in server.
