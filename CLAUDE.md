# LLMIO

@AGENTS.md

Use the repository [task map](docs/README.md) to find the owning module, constraints and focused checks. For console work also read [webui/AGENTS.md](webui/AGENTS.md) and the [frontend guide](webui/README.md). Before development, sync, branch cleanup or release, follow [fork maintenance](docs/fork-maintenance.md). Commit, push and release each require separate approval.

- Start with `make doctor`, then `make setup`. Use `make dev` for isolated development or `make preview` for disposable demo data. `make run` is **not** a preview: it requires a built UI and defaults to `./db/llmio.db`.
- Use `make check-plan` for a read-only preview and [local checks](docs/commit-check.md) for staged validation. Production builds embed `webui/dist`; `devui` is for development and tests only. Formatting and dependency changes are explicit operations, not startup steps.
- For deployment, environment variables, Docker and client configuration see [README](README.md). Set `TOKEN` before exposing the service. Keep credentials out of source, logs and responses. Do not operate on a live database or call a paid upstream without permission.
