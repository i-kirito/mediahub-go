# Web Assets & Templates (`web/`)

This directory holds static assets and HTML templates embedded directly into the `mediahub` single binary via `embed.go`.

- `static/`: CSS, JS, icons, and static files served once Go takes over frontend routes.
- `templates/`: Go `html/template` pages migrated 1:1 from MediaHub Jinja2 templates in later stages.

During Stage 0, all non-taken-over frontend routes transparently fall back to the legacy Python MediaHub upstream through `internal/web/strangler_proxy.go`.
