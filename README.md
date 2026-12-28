S3Duck-TUI 🦆
======

[![CI](https://github.com/nexusriot/s3duck-tui/actions/workflows/ci.yml/badge.svg)](https://github.com/nexusriot/s3duck-tui/actions/workflows/ci.yml)

Terminal UI client for S3-compatible object storage — a TUI implementation of [S3Duck](https://github.com/nexusriot/s3duck) in Go ([tview](https://github.com/rivo/tview), AWS SDK for Go v2). Works with AWS S3 and any S3-compatible service (MinIO, Ceph RGW, Backblaze B2, Yandex/VK Cloud, …).

Features
-------------

- Multiple profiles: static keys, `~/.aws` profiles (SSO, assume-role), anonymous access
- Browse, filter and search buckets; streamed listings that stay responsive on huge prefixes
- Downloads (parallel, resumable from 8 MiB) and uploads (resumable from 64 MiB) with progress, ETA and a background transfer queue
- Copy / move / rename (cross-bucket and cross-profile), dual-pane Midnight Commander–style layout
- Sync in any direction (including two-way) with a dry-run plan (always shown in the TUI); saved jobs
- Versions, metadata, tags, storage classes, Glacier restores, presigned links (with QR codes)
- Preview (text, JSON, CSV, archives, logs, images), edit in `$EDITOR`, diffs
- Object ACLs, Object Lock, lifecycle and CORS rules edited with a diff before saving
- Filter and search by name, size, age, date and storage class; optional mouse support
- Safe delete (trash), read-only profiles, undo, activity log
- Headless commands (`ls`, `cat`, `cp`, `mv`, `rm`, `sync`, …) for scripts and cron
- Configurable keymap, themes and custom commands

See [docs/DESIGN.md](docs/DESIGN.md#feature-reference) for the full feature reference.

![Browsing a bucket, with the details panel](resources/02-browse.png)

More screenshots in [resources/](resources/).

Install
-------------

```
go install github.com/nexusriot/s3duck-tui/cmd/s3duck-tui@latest
```

or build from source with `go build ./cmd/s3duck-tui` (`make build` or `make debs` builds in a pinned container and needs only Docker; see [Building and packaging](docs/DESIGN.md#building-and-packaging)).

Quick start
-------------

Run `s3duck-tui`, press `Ctrl+N` to create a profile (or `Ctrl+I` to import one from `~/.aws`), then `Enter` to open it. `Ctrl+H` shows all hotkeys.

Profiles are stored in `~/.config/s3duck-tui/config.json`. A minimal one:

```json
[
  {
    "name":       "minio-local",
    "base_url":   "https://s3.example.com",
    "region":     "us-east-1",
    "access_key": "AKIA...",
    "secret_key": "..."
  }
]
```

Open a profile straight at a location, or use it without the TUI:

```
s3duck-tui -p minio-local s3://bucket/prefix/
s3duck-tui ls -p minio-local s3://bucket/
```

Documentation
-------------

- [docs/CONFIGURING.md](docs/CONFIGURING.md) — command line, headless commands, profile options, keymap, themes, custom commands, sync jobs, hotkeys
- [docs/DESIGN.md](docs/DESIGN.md) — architecture, packages, concurrency, testing, building and packaging, full feature reference
- [docs/REFACTOR.md](docs/REFACTOR.md) — refactoring notes and rationale

License
-------------

See [LICENSE](LICENSE).
