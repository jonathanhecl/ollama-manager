# Auto repair

Objective: turn the "Fix blank replies" flow into an "Auto repair" flow that tests a local model and fixes unsafe stop tokens, missing thinking/tools template tags, optional draft download + speculative drafting tuning, and optional vision projector download, rebuilding the same model name in place.
Branch: feat/auto-repair
Test runner: `go test ./internal/server -run 'AutoRepair|StopFix|Repair'`

## Specs

- S1: Auto repair checks whether the model answers with its current stops or returns blank; if a stop token causes the blank reply, it fixes it in place.
- S2: Auto repair checks whether the model advertises the thinking capability/tag and adds it when the model metadata or template signals support it.
- S3: Auto repair checks whether the model advertises the tools capability/tag and adds it when the model metadata or template signals support it.
- S4: Auto repair checks whether the model has a draft (acceleration) model; if missing and an HF draft companion is available, it lets the user download and attach it, then probes different `draft_num_predict` values to find the best throughput for the user's machine and persists the winner.
- S5: Auto repair checks whether the model has vision (projector); if missing and an HF vision projector is available, it lets the user download and install it.
- S6: The repair keeps the same model name in place instead of creating a `:fixed` copy.
- S7: Detection must be organic from runtime/model metadata (Ollama `/api/show` capabilities, template markers, installed reference models, HF repo files), never from hardcoded model names or architectures; unknown signals degrade gracefully with an explanation.
- S8: The existing manual repair flow and stop-fix endpoints remain available.

## Tasks

- T1 (S1-S8): [x] Backend preview/apply API for auto repair with in-place rebuild, companion downloads, draft tuning and restore-on-failure; route inline. `go test ./internal/server` ok.
- T2 (S1-S8): [x] Backend unit tests with fake Ollama server; route inline. `TestAutoRepair*` passed.
- T3 (S1-S8): [x] Frontend auto repair modal, i18n and docs; route inline. `node --test testing/auto-repair.test.mjs` passed.

## Log

- L1: User request verbatim: "me gustaria tener un AUTO REPAIR, en el mismo fix blank repair, convertirlo en "auto repair", este boton prueba el modelo, primero revisa responde bien el stop o responde en blanco, si encuentra el error lo corrije; luego revisa si tiene think, no tiene el tag entonces lo añade; tambien revisar si tiene o no tiene tools, para añadir el tag si le falta; tambien revisa si tiene modelo de acceleración, si no tiene permite descargarlo, y una vez lo tenga, el sistema podría probar si el draft se ajusta en caracteres, podría hacer algunas pruebas con diferentes numeros de draft hasta encontrar el mejor rendimiento para el equipo del usuario; si no tiene vision, dar la posibilidad de cargarle el modelo de vision para descargarlo e instalarlo. Creo q con esto tendriamos todo lo necesario, verdad? Esto haría mas comodo reparar modelos de hf. si puede usar el mismo nombre el modelo mejor :D"
- L2: Explored existing stop-fix and repair code. Ollama create supports `from` + `draft_files`; attaching a projector requires a `files` rebuild; `draft_num_predict` is a Modelfile/request option. AGENTS.md forbids hardcoding model-name/architecture detection.
- L3: Implemented `internal/server/model_auto_repair.go` (preview/apply, in-place snapshot rebuild, HF companion lookup, draft_num_predict benchmark + persistence, restore on failed verification), routes in `server.go`, tests in `model_auto_repair_test.go`, UI in `web/app-stopfix.js` + i18n/CSS/index/docs, and frontend test in `testing/auto-repair.test.mjs`. Verified: `go test ./internal/server`, `node --test testing/auto-repair.test.mjs`.
- L4: User requested verbatim: "pense que haría los tests de draft sería mas visual, poder ver como fue en cada prueba en tiempo real." Added SSE `draft_tuning` running/done events per candidate, live benchmark table with pending/running/done rows and best-so-far highlight in `web/app-stopfix.js`, i18n/CSS/index asset bump, and test assertions. Verified: `go test ./internal/server -run TestAutoRepair`, `node --test testing/auto-repair.test.mjs` (3/3).
- L5: User reported verbatim: "cuando intente aplicar, no se si probo los niveles de draft. pero luego de un rato tiro este error:" with screenshot of `verification probe failed ... llama-server completion error: Compute error.; the previous model was restored`. Split apply into verified core rebuild first, then separate draft attach/verify. If draft fails, restore repaired core without draft, keep core fixes, warn and skip tuning; if core fails, restore original. Live tuning table now appears only when `draft_tuning` starts. Verified: `go test ./internal/server -run TestAutoRepair`, `node --test testing/auto-repair.test.mjs` (3/3).
- L6: User requested verbatim: "me gustaria tener mas feedback, como tener forma de ver cada paso a paso. en lugar de un texto generico sin cambios." Preview now streams SSE `preview_progress` events with per-step running/done/error states (read model, current probe, no-stops probe, stop evaluation, capability check, companion lookup, plan build); modal renders a live checklist and clears it when the plan arrives. i18n EN/ES, CSS, asset bumps, docs, and tests updated. Verified: `go test ./internal/server -run TestAutoRepair`, `node --test testing/auto-repair.test.mjs`.
- L7: User requested verbatim: "si ya tengo el draft, no quiero que necesite elegirlo manualmente, se supone que lo tengo que lo use." Auto repair now preselects the suggested draft companion in the modal and reuses an already-present Ollama blob by companion SHA-256 instead of downloading it again; choosing "Do not download a draft" still opts out. Backend helper tests and frontend assertions added; asset bumped. Verified: `go test ./internal/server -run TestAutoRepair`, `node --test testing/auto-repair.test.mjs`.
