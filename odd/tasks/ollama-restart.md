# Ollama Restart

## User Request

> tengo un problema, ollama se colapso/saturo. me gustaria tener forma de reiniciarlo, para que vuelva a estar operativo. [image-3.png]para ello me gustaria tener un boton, en el modal de RAM, donde puedo quitar modelos, tener un boton extra que sea reiniciar ollama :)

## Implementation

- Added `POST /api/ollama/restart` (authenticated) with a local-instance guard; remote Ollama URLs are rejected.
- Local restart terminates `ollama serve` processes (SIGTERM, then SIGKILL after 8s fallback), starts a detached `ollama serve` from the previously running executable (falling back to `ollama` in `PATH`), and waits up to 90s for `/api/version` to respond again.
- Platform files: `internal/server/ollama_restart.go`, `ollama_restart_unix.go`, `ollama_restart_windows.go`.
- The Models in memory (RAM) modal now has a `Restart Ollama` button next to Refresh / Unload all. It asks for confirmation, shows a restarting state, posts to the restart endpoint, reports success/failure via toast, and refreshes the running models, loaded state, status, and model list.
- Added EN/ES i18n labels, backend handler tests, and frontend static tests.
- Bumped `i18n.js` and `app-downloads.js` assets to `v=20261224_12`.

## Verification

- `go test ./internal/server -run 'TestIsLocalOllamaURL|TestHandleRestartOllama|TestAutoRepairPreview' -count=1`
- `node --check web/app-downloads.js web/i18n.js`
- `node --test testing/running-restart.test.mjs testing/auto-repair.test.mjs` (6/6)
