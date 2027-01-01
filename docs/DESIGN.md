# S3Duck-TUI — Design Notes

Internal reference covering concurrency model, key design decisions, and known constraints. For user-facing docs see [README.md](../README.md).

---

## Architecture

Layered by **testability seam** rather than by MVC letter: what a package depends on decides what can be asserted about it.

```
cmd/s3duck-tui/main.go
        │
        ▼
internal/cli             ← argument parsing, s3:// URIs, usage text
internal/headless        ← ls / cat / cp / mv / rm / presign / stat / du / find / sync without the TUI. No tview.
internal/controller      ← app state, keybindings, screen wiring (the remaining glue)
   ├── internal/session   ← Pane: location, listing, selection, history. No tview.
   ├── internal/ops       ← Download/Upload/Copy/Sync/Archive/Batch/Purge as values over narrow S3 ports. No tview.
   ├── internal/jobs      ← transfer queue, status badge, completion notices. No tview.
   ├── internal/model     ← S3 SDK wrapper, all network I/O
   ├── internal/config    ← JSON profile persistence
   ├── internal/profile   ← stored profile → model connection; which profile -p names
   ├── internal/qrterm    ← QR codes as half-block text
   ├── internal/imgterm   ← image decode/scale, half blocks, Kitty / iTerm2 / Sixel
   ├── internal/syncer    ← sync engine: scan, plan, apply, two-way base, saved jobs. No tview.
   ├── internal/match     ← the text / glob / regex query and its conditions (filter, search, marks, excludes, find)
   ├── internal/pager     ← pages of a remote text and following its end. No tview, no network.
   ├── internal/buildinfo ← the version, commit and build time the linker sets
   ├── internal/usercmd   ← commands.json: parsing, placeholders, quoting, environment
   ├── internal/utils     ← small helpers (path split, rand string, clipboard)
   └── internal/ui/
        ├── shell        ← overlay stack + the non-blocking UI update queue
        ├── theme        ← palettes, theme.json, the colour-remapping screen
        ├── term         ← the terminal screen: Ctrl+H told apart from Backspace, no drawing while suspended
        ├── widgets      ← pure tview widget construction, no business logic
        ├── flows        ← the one Runner that drives any ops.Operation
        └── screens      ← self-contained overlay screens (transfers)
```

| Layer | Depends on | Testable by |
|---|---|---|
| `session` | `model`'s and `config`'s plain types (`*model.Object`, `*config.Config`) | plain unit tests |
| `jobs` | nothing | plain unit tests |
| `ops` | narrow S3 ports, a `Reporter` (and `model`'s types) | fake store + recording reporter |
| `headless` | `profile`, `model`, `config`, `cli`, `match`, `ops`, `qrterm`, `syncer` | the real SDK against an in-memory S3 fake |
| `qrterm`, `imgterm` | nothing networked | plain unit tests |
| `syncer` | `model`, `ops`, `match`, `config` | pure planner tests + the headless suite's fake S3 |
| `pager` | a function that reads a range | plain unit tests |
| `match`, `usercmd` | nothing | plain unit tests (`match` through the controller's matcher tests and `find`'s) |
| `ui/theme` | tcell | unit tests on a tcell simulation screen |
| `ui/*` | tview | by hand, plus unit tests for the pure render helpers |

DESIGN.md used to argue that `internal/controller` had to be large "because the modal flows are deeply coupled to tview's callback/page model; splitting them would mean passing around opaque page/modal handles". The premise was right and the conclusion was not — see [REFACTOR.md](REFACTOR.md). Handles had to be passed because an operation asked the user questions by *calling into* tview; once an operation emits an `ops.Question` and blocks on the answer instead, it needs no handle at all, and one runner renders every question for every operation.

What is left in `internal/controller` is wiring, and it is still split by feature: `controller.go` (browser screen, navigation, listing, copy/move/rename/delete, search) plus `profiles.go` (the profiles screen), `sync.go`, `objectmeta.go`, `versions.go`, `keymap.go`, `listing.go`, `failures.go`, `localpane.go`, `usage.go`, `preview.go`, `imagepreview.go`, `edit.go`, `newobject.go`, `qrcode.go`, `themes.go`, `commands.go` (custom commands), `twoway.go` and `syncjobs.go` (two-way sync and saved jobs, over `internal/syncer`), `previewlogs.go` (log preview), `match.go`, `guard.go`, `trash.go`, `verify.go`, `notify.go`, `audit.go`, `options.go`, `crossprofile.go`, `otherprofile.go`, `duplicates.go`, `overwrite.go`, `columns.go`, `archive.go`, `bucketconfig.go`, `bulk.go`, `deleted.go`, `purge.go`, `desktopnotify.go`, `difflocal.go`, `export.go`, `listingexport.go`, `location.go`, `marks.go`, `presignput.go`, `previewfmt.go` and `restores.go`, among others. `internal/model` mirrors the shape: `model.go` plus `sync.go`, `object.go`, `versions.go`, `copy.go`, `content.go`, `conflicts.go`, `write.go`, `checksum.go`, `local.go`, `bucketconfig.go`, `explain.go`, `purge.go` and `resume.go`.

The tree is `gofmt`-, `go vet`- and `staticcheck`-clean; keep it that way. Controller actions that report exclusively through modals (`Delete`, `Upload`) return nothing rather than an always-nil `error`, so a caller can't be misled into writing a dead error branch.

## Package overview

The project is layered by **testability seam**: what a package is allowed to
depend on decides what can be asserted about it. `internal/session`, `internal/jobs`
and `internal/ops` know nothing about the terminal; tview is touched only by
`internal/ui/*` and by the controller's own screen wiring (`internal/controller`
builds its forms and lists directly); `internal/model` is the only place that
touches the network.

```
                        +-----------------------------+
                        |    cmd/s3duck-tui/main.go   |
                        +--------------+--------------+
                                       |
                                       v
       +----------------------------------------------------------------+
       |                      internal/controller                       |
       |        screen wiring: keymap, action table, navigation         |
       |         (controller.go = browser, profiles.go = list)          |
       +--+-------------+------------+-------------+----------------+---+
          |             |            |             |                |
          v             v            v             v                v
   +-------------+ +----------+ +---------+ +--------------+ +-------------+
   |   session   | |    ops   | |   jobs  | |  internal/ui | |   config    |
   |  Pane:      | | Download | | Queue,  | |  shell   -+  | | ~/.config/  |
   |  location,  | | Upload   | | badge,  | |  widgets  |  | | s3duck-tui/ |
   |  listing,   | | Copy     | | notices | |  flows    |  | | config.json |
   |  selection, | | Sync     | |         | |  screens  |  | +-------------+
   |  filter,    | | over     | |         | |           |  |
   |  history    | | narrow   | |         | |           |  |
   |             | | ports    | |         | |           |  |
   +------+------+ +----+-----+ +---------+ +-----------+--+
          |             |                               |
          +------+------+                               v
                 |                             +-----------------+
                 v                             |      tview      |
       +-------------------+                   +-----------------+
       |   internal/model  |
       |  AWS SDK v2 wrap  |
       +---------+---------+
                 |
                 v
       +-------------------+
       |  internal/utils   |
       |  SplitFunc,       |
       |  RandStr,         |
       |  CopyToClipboard  |
       +-------------------+
```

The arrows are the layering, not every import: the controller also calls
`internal/model` and `internal/utils` directly, and `internal/ui/flows` drives
`internal/ops` and `internal/jobs`.

`internal/ops` holds the long-running operations (download, upload, copy/move,
sync) as plain values over narrow interfaces, so their orchestration —
overwrite decisions, the worker pool, cancellation, verification, the retry
set — is unit-tested against a fake store rather than a live endpoint. `internal/ui/flows` holds the
single runner that drives any of them: confirmation, job registration, the
Background/Cancel modal, the progress throttle and the summary, written once.
`internal/ui/shell` owns every overlay (handles, not page names) and the UI
update queue that never blocks. See [REFACTOR.md](REFACTOR.md).

#### Packages

| Path | Responsibility |
| --- | --- |
| `cmd/s3duck-tui/main.go` | Thin entrypoint: dispatches a leading subcommand to `internal/headless`; otherwise parses the command line, prints `--help` / `--version`, validates the launch against the profiles (exit status 2 on a mistake), then runs the controller's tview loop. |
| `internal/headless` | The subcommands (`ls`, `cat`, `cp`, `mv`, `rm`, `presign`, `stat`, `du`, `find`, `sync`) that run without the TUI: argument parsing, the profile's guards, and the commands themselves over the model. Tested end to end against an in-memory S3 fake through the real SDK. No tview. |
| `internal/syncer` | The sync engine shared by the TUI and `sync`: `Spec`, the scan (`Collect`, excludes, trash and symlink filtering, checksums), the one-way and two-way planners, `ApplyOp`, the `ops.Sync` builders, the two-way base files and saved jobs (`JobSpec` / `Job`). No tview. |
| `internal/match` | The text / glob / `re:` query used by the filter, the search, sync excludes and `find --name`. |
| `internal/usercmd` | `commands.json`: loading, placeholders, quoting and the `S3DUCK_*` environment. |
| `internal/profile` | `ModelConfig` (the single place a stored profile becomes a model connection) and `Resolve` (which profile `-p` names), shared by the TUI and the headless commands. |
| `internal/qrterm` | QR codes as half-block text, for tview or a plain ANSI terminal. |
| `internal/imgterm` | Image decoding (with a decompression-bomb cap), box-filter downscaling, half-block cells, and the Kitty / iTerm2 / Sixel encoders and their detection. No tview. |
| `internal/cli` | The command line and the `s3://` URI form: argument parsing (flags before or after the location), `ParseS3URI` / `FormatS3URI`, notification modes, the usage text. No UI, no network. |
| `internal/controller` | Application state and event handling. Owns the action table, modal flows (create/edit profile, create bucket/folder, download, upload, overwrite prompt, summary, delete confirmation), listing order, selection scoping per `bucket:path`, and goroutine→UI marshalling. Split by feature: `sync.go` (the sync form and plan preview over `internal/syncer`), `twoway.go`, `syncjobs.go` (saved sync jobs), `commands.go` (custom commands), `objectmeta.go`, `versions.go`, `duplicates.go`, `crossprofile.go`, `columns.go`, `edit.go`, `newobject.go` (new object in `$EDITOR`), `qrcode.go` (link dialog and QR overlay), `imagepreview.go`, `themes.go`, `overwrite.go`, `previewfmt.go` (the preview's decoders and formatters), `difflocal.go` (object vs local file), `archive.go` (download as one archive), `marks.go` (mark by pattern / invert), `restores.go` (the Glacier restore tracker), `bucketconfig.go` (the bucket dashboard and tag editor), `export.go` (profile export), plus `keymap.go` (bindings as data), `listing.go` (streamed, cancellable listings), `opresult.go` (the failure ledger behind the delete, batch-rename and trash-restore reports; everything the runner drives reports through `ops.Result`), `localpane.go` (the local-filesystem pane), `usage.go` (the du browser), `preview.go` (preview + version diff), `match.go` (the controller's aliases over `internal/match`), `guard.go` (read-only and profile identity), `trash.go`, `verify.go`, `notify.go`, `desktopnotify.go`, `audit.go`, `options.go`, `profiles.go` (the profiles screen), `otherprofile.go` (panes on different profiles), `location.go` (go-to and `s3://` URIs), `presignput.go`, `listingexport.go`, `bulk.go`, `deleted.go` and `purge.go` (versioned-bucket tools), among others. |
| `internal/session` | One browser pane: location (bucket, prefix, local dir), object map, selection sets per listing scope and filter, all behind one mutex, plus the back/forward history, which only the UI goroutine touches and so has no lock. The controller holds `panes [2]*session.Pane`; navigations, listings and transfers capture what they act on — the pane, or its bucket — on the UI goroutine, so a `Tab` cannot redirect them. No tview. |
| `internal/ops` | Long-running operations (`Download`, `Upload`, `Copy` for copy and move, `Sync`, `Archive` for a download into one .tar.gz/.zip, `Batch` for bulk storage-class / restore / metadata edits, `Purge` for version deletes) as values implementing `Operation`. They depend only on narrow ports (`Fetcher`, `Pusher`, `Checker`, `FS` and `Gate` in `ports.go`, `Mover` in `copy.go`, `Opener` in `archive.go`, `VersionDeleter` in `purge.go`; declared consumer-side; `Fetcher`, `Pusher`, `Checker`, `Mover` and `Opener` are satisfied by `*model.Model`, `FS` by `ops.OSFS` and `Gate` by `*jobs.Queue`; `Pusher` is `UploadTargets`, which sends exactly the list it is given) and on a `Reporter` they emit progress and questions through — so an overwrite prompt is a value, not a call into tview. Unit-tested against a fake store. No tview. |
| `internal/jobs` | The background transfer queue: `Job`/`Queue`/`View`, the concurrency gate, the header's transfer badge and the completion notices. No tview. |
| `internal/ui/shell` | Every overlay and every UI update made off the UI goroutine. `Push` returns a `*Layer` whose page name nobody else holds, so two flows cannot destroy each other's modal; `Do` appends to a pending list and returns, so it never blocks from any goroutine (`QueueUpdateDraw` waits on the event loop, and calling it *from* the event loop deadlocks). |
| `internal/ui/flows` | The single `Runner` that drives any `ops.Operation`: confirmation, job registration, the Background/Cancel progress modal, the redraw throttle, and the summary with its Retry and Export buttons. Plus the pure rate/ETA and report-text helpers. |
| `internal/ui/screens` | Self-contained overlay screens that own their own widgets — currently the transfers panel. |
| `internal/ui/theme` | Colour themes: the built-in palettes, `theme.json`, and the `tcell.Screen` wrapper that remaps every cell's named colours on the way to the terminal. |
| `internal/ui/widgets` | Pure tview construction. Builds the main flex layout (object list + details panel), modal helper, profile form, local-file browser, hotkeys / about pop-ups. Contains the version string. |
| `internal/model` | S3 layer (`model.go` plus `sync.go`, `object.go`, `versions.go`, `copy.go`, `content.go`, `conflicts.go`, `write.go` for per-profile write options and MIME derivation, `checksum.go` for integrity, `local.go` for the local pane's listings and upload expansion, `bucketconfig.go` for the dashboard's reads and their error classification, `explain.go` for AccessDenied explanations, `purge.go` for version listing/deletes and deleted-object discovery, `resume.go` for download partials). Wraps `s3.Client`, `s3manager.Downloader/Uploader`, custom endpoint resolver, a static-credentials provider (or, with `aws_profile`, the SDK's own resolution through `WithSharedConfigProfile`), and TLS skip-verify. Exposes high-level operations: `List` / `ListStream`, `ListBuckets`, `ListObjects` / `ListObjectsStream`, `DownloadTarget`, `SafeLocalPath`, `Upload` / `PrepareUpload` / `UploadTargets`, `CopyObject` / `CopyObjectSized`, `CopyKeys` / `MoveKeys`, `Conflicts` / `PlannedCopyKeys`, `CrossCopy`, `GetObjectContent` / `PutBytes` / `CurrentETag`, `OpenObject`, `HeadObject`, `PutObjectMeta`, `ObjectTags` / `PutObjectTags`, `SetStorageClass`, `RestoreObject`, `ListVersions`, `RestoreVersion`, `DeleteVersion`, `DownloadVersion`, `GetVersionContent`, `GetObjectHead`, `ObjectChecksum` / `VerifyLocalFile` / `LocalChecksum` / `RemoteChecksums`, `MimeForName` / `MimeForFile`, `WalkDir` / `LocalTargets`, `ResolveDownloadObjects`, `Delete`, `DeleteKey`, `DeleteBucket`, `UploadFile`, `WalkLocal` / `WalkLocalTree`, `ListRemoteEntries`, `EmptyBucket`, `CreateBucket`, `CreateFolder`, `MakeBucketPublic`, `BucketConfig` / `RefreshBucketConfig` / `PutBucketTags`, `ListMultipartUploads` / `AbortMultipartUpload`, `PresignGetURL`, `GetBucketLocation`, `RefreshClient`, `NormalizePrefix` / `NormalizeTypedPrefix`. The calls that reach S3 take a `context.Context`, except `CreateBucket`, `DeleteBucket`, `CreateFolder`, `MakeBucketPublic`, `GetBucketLocation`, `RefreshClient`, `PresignGetURL`, `PresignPutURL` and the multipart-upload listing/abort. Taking one is not the same as being cancellable: some short controller flows still pass `context.Background()` (a single rename, metadata and storage-class rewrites, version actions, the editor's save, the overwrite pre-scans). Implements `progressReader` / `progressWriterAt` for live byte-count progress. |
| `internal/utils` | Small helpers: path-split rune predicate (`SplitFunc`), random string (`RandStr`), clipboard write (`CopyToClipboard`). |
| `internal/config` | JSON profile storage in `~/.config/s3duck-tui/config.json` — load, write, append, copy, delete, and `SaveLocation`, which patches only one profile's `last_bucket` / `last_prefix` on disk and never writes a config that failed to load; auto-creates the directory (`0700`) and file (`0600`) on first run. An explicit save over an unreadable file first moves it aside to `config.json.bak` (then `.bak.1`, `.bak.2`, …, never overwriting an earlier backup). `awsshared.go` parses `~/.aws/credentials` / `~/.aws/config` for the profile import. |
| `e2e` | The end-to-end suite (build tag `e2e`): builds the real binary, drives it in a tmux session per test against MinIO, and asserts on what the server and the disk hold. `docker-compose.yml` and `run.sh` make it hermetic (`make e2e`), in the same image the builds use. |

#### Data flow

1. **Startup** — `main` builds a `Controller`, which builds a `View` and loads `Params` from `internal/config`. The profile list is rendered first.
2. **Open profile** — selecting a profile goes through `profile.ModelConfig` (the single place a stored profile becomes a connection: credentials, throughput cap, write options) and `model.NewModel`, which builds the AWS config — custom endpoint resolver, then either static credentials or the SDK's own resolution for the profile's `aws_profile`, plus a per-phase-timeout HTTP client with optional `InsecureSkipVerify`. If the profile remembers a location, it is reopened there.
3. **Browse** — selecting a bucket triggers `RefreshClient` (resolves bucket region via `GetBucketLocation`, cached per bucket; the calls about it then go through the client for that region, and on failure through the profile's). A bucket picked from the list on screen is not looked up again with `ListBuckets`. Subsequent navigation uses `ListStream(ctx, prefix, bucket, onPage)` with `Delimiter="/"`, rendering folders + files as pages arrive; `Esc` cancels and whatever arrived stays browsable. A pane pointed at a local directory reads it with `WalkDir` instead.
4. **Transfer** — long-running operations (download / upload / copy / sync, and the delete / scan flows) run in goroutines with a `context.Context` that the cancel button on the progress or wait modal can cancel. Progress is reported through `shell.Do`, which never blocks whichever goroutine calls it; failures accumulate in an `ops.Result` (download, upload, copy/move, sync) or, for delete, batch rename and trash restore, an `opResult`, so the final report can export them and, where a retry makes sense, re-run exactly what failed.
5. **Selection scope** — multi-select state is keyed by `bucket:path`, so selections survive navigation in and out of folders.
6. **Sync** — `Ctrl+E` scans both sides (local tree and/or remote prefixes), drops anything matching the run's exclude patterns, optionally resolves per-file checksums, diffs them with the pure `syncer.Plan`, shows the resulting plan, and only then applies it through the same transfer-job machinery as downloads and uploads. `=` runs the same diff read-only across the two panes, by name and size only.

---

## Testing strategy

Three suites, split by what they can actually establish.

**Unit tests** cover the pure functions — planners, formatters, parsers, comparators (`syncer.Plan`, `deleteConfirmText`, `filterSortObjects`, `ParseRestoreStatus`, `ParseAWSProfiles`) — and, since the `ops` refactor, the *orchestration* as well.

That second half is new and is the point of `internal/ops`. An operation depends only on narrow interfaces declared by the consumer — `Fetcher`, `Pusher` (whose one method is `UploadTargets`), `Checker`, `FS` and `Gate` in `internal/ops/ports.go`, `Mover` beside its only user in `internal/ops/copy.go` — and `*model.Model` satisfies them directly. A fake therefore implements a handful of methods rather than sixty: the shared doubles — fetcher, checker, in-memory filesystem, gate and scripted reporter — are one ~240-line file (`internal/ops/fake_test.go`), with the mover and pusher fakes beside the tests that use them, and the decisions that matter run against it in milliseconds: a download's two-phase resolve, its overwrite answers, the worker pool (including that a configured width is the width actually used), cancellation draining, verification accounting and the retry set; a copy's item-versus-object accounting, that a skipped file is neither done nor recorded as moved, and the skip set it hands the undo; an upload sending exactly its target list; that a cancel mid-run is reported as a cancel rather than as failures; and — the one with the sharpest failure mode — sync's writes-then-deletes barrier, including that a failed write cancels the delete phase and says why. Those are the branches that used to be reachable only by driving the real TUI against a live endpoint, which is to say the ones most likely to be wrong were the least tested.

**Integration tests** (build tag `integration`) run against a live S3-compatible endpoint, in `integration*_test.go` files named for what they cover. For the calls the model makes, in `internal/model/`: `integration_test.go` (the shared setup and the core transfer, versioning and copy paths), `integration_write_test.go` (content type, SSE and the exact upload target list), `integration_checksum_test.go`, `integration_copy_test.go`, `integration_content_test.go`, `integration_versions_test.go`, `integration_browse_test.go`, `integration_archive_test.go` (the archive operation, the `OpenObject` port it streams through, and the key shapes and mid-run changes a fake store cannot produce), plus `integration_purge_test.go` and `integration_resume_test.go`. For the flows the controller composes from them, in `internal/controller/`: `integration_test.go` (sync in both directions, the exclude guard, safe delete's trash round trip) and `integration_preview_test.go`, `integration_restores_test.go`, `integration_bucketconfig_test.go` and `integration_difflocal_test.go` (the preview formatter, the restore tracker, the bucket dashboard and the local diff against what a server really sends). They exist because the most important properties of this code are unobservable without a server:

- a version restore *adds* a version rather than rewinding the history
- a `DeleteVersion` leaves no delete marker, while an ordinary delete does
- `ListObjectVersions` is prefix-based, so a sibling `x.bak` must be filtered out of `x`'s history
- a storage-class change preserves metadata (`MetadataDirective` stays at COPY)
- `DeleteKey` refuses a prefix-like key **and removes nothing**
- the session token actually reaches the wire — a bogus one is rejected while the same credentials without one succeed, which is the only way to verify that fix short of real STS
- an uploaded object's stored `Content-Type` is the derived one (and an unrecognisable body keeps the server's default) — the client can only prove what it *sent*
- a requested checksum is really stored, a locally computed one matches it, and a tampered local file is detected — plus the ETag fallback for a single-part object
- a multipart upload made with a checksum algorithm is *not* reported as a mismatch (its stored checksum is a checksum-of-parts, recognisable only from the ETag)
- a multipart copy succeeds under a profile that sets `checksum_algo`, and so does a single-request one
- `UploadTargets` writes exactly the target list it is given — one file and one empty-folder marker, and nothing else from the directory they sit in
- a ranged read returns exactly the requested window, and asking for more than the object holds returns the object rather than an error
- `GetVersionContent` reaches a specific old version, which is what the diff needs
- a HEAD of a missing key is recognised as *not found* — it carries no body, so the error arrives untyped and its code differs by backend, and the restore tracker would otherwise re-check a deleted object every minute forever
- a real lifecycle rule keeps its scope through the summary, including the rule-level `Prefix` the SDK marks deprecated but a server still returns
- an object deleted between the listing and its turn in an archive is left out and reported, while one that fails mid-body abandons the archive rather than leaving a corrupt file
- the head of a gzip or a minified JSON document larger than the preview window still renders: the decoder meets the cut mid-stream and the re-indenter needs no closing brackets
- `ListObjectsStream` reports a cancelled context instead of running to the end. The same test also asserts paging and the early stop, but with 12 keys in one 1000-key page it cannot fail on either; only the cancellation half really checks anything

They skip entirely without `S3DUCK_TEST_ENDPOINT`, so a tagged run on a machine with no server is a no-op rather than a failure. `make test-integration` brings up a throwaway MinIO in Docker — the same pinned `alpine/minio` image, on a tmpfs `/data`, that CI uses — and tears it down again. Individual tests skip themselves when the endpoint lacks the feature (SSE-S3 needs a KMS MinIO does not configure by default, versioning may be unsupported) rather than failing against a legitimate backend.

**Neither of the first two covers** the wiring of the terminal: a keypress reaching the right action, a modal appearing over the right layer, a dialog's answer reaching the operation behind it. The pieces are unit-tested — the layer stack (`ui/shell`), the report/progress text (`ui/flows`), the transfers panel's row text (`ui/screens`), and in `ui/widgets` the clamp arithmetic plus the hotkey panel itself, rendered onto a tcell simulation screen and driven with real key events (see *Overlay sizing*) — but only the real binary shows them composed.

**The end-to-end suite** (`e2e/`, build tag `e2e`) drives exactly that. `TestMain` builds the binary from the working tree; each test starts it in its own tmux server with its own HOME (config, downloads, `XDG_STATE_HOME`) and its own bucket, types at it with `send-keys`, reads the screen with `capture-pane`, and asserts on what MinIO and the disk hold — never on what the app reported. tmux is the terminal because it is one: capture-pane returns the rendered grid as text, so a test waits for a dialog's own wording rather than for a sleep, and `settle` (two identical captures 60 ms apart) keeps the next key from racing the redraw. A failing test logs its last screen, which is usually the whole story; `remain-on-exit` keeps a crashed binary's panic on that screen. The cursor is located through the details panel's `FullPath` line (single pane) or by narrowing the listing with the filter (dual pane, which has no details panel).

The scenarios are chosen by where a dialog's answer decides what happens to data — the seams the 2026-10 review found its worst bugs in: undo after *Skip existing* (file and folder), the local pane's upload of a highlighted or marked file, a config that fails to parse, a folder delete beside a same-stem sibling, and a delete-extraneous sync on a safe-delete profile with an exclude. Each data scenario was run against a binary built from the commit before its fix (`S3DUCK_E2E_BINARY`) and fails there with a statement about the bucket ("`src/a.txt` holds DST-A, want SRC-A"), not a timeout.

The feature files (`e2e/preview_test.go`, `marks_test.go`, `archive_test.go`,
`diff_test.go`, `bucketconfig_test.go`, `restores_test.go`, `profiles_test.go`)
extend the same method: each feature through its real keys, then the inputs that
make a dialog say something rather than do something — a pattern matching
nothing, a regex that does not compile, a file name that is really a path, a
zero-byte object, and a key or profile name that looks like a colour tag. That
last pair is what found the escaping bug below, and it found it through the
harness itself: the cursor is located through the details panel's `FullPath`
line, so a key the panel was swallowing could not be reached at all.

`e2e/links_test.go`, `profiles_test.go`, `bucketconfig_test.go` and
`transfers_test.go` end each scenario at the far side of the feature rather
than at the screen: a `PUT`
and a `GET` with no credentials through the links the app made, the bucket's
versioning status read back, the options form's result read back from
`config.json`, and the notification as the bytes the app wrote — a stand-in
`notify-send` recording its argv, and `tmux pipe-pane -O` capturing the raw
OSC 777 passthrough before tmux interprets it. The harness's `startTUIWith` passes the
binary extra environment (an empty `DISPLAY`, so a run on a desktop host never
touches the real clipboard and the app shows what it would have copied) and
command-line arguments.

Below the terminal, the same round's wire behaviour is unit-tested against an
`httptest` server standing in for S3 (`internal/model/anonymous_test.go`):
what was sent — method, query, `Authorization`, body — is recorded and
asserted, which is the only way to tell an unsigned request from a server that
ignores signatures.

Coverage across all three suites is measured with a `-cover` build of the
binary and one `GOCOVERDIR` (the commands are in the README's *Testing*). A
coverage build flushes its counters only on a normal exit, so with `GOCOVERDIR`
set the harness's cleanup closes overlays and presses `Ctrl+Q` before killing
the tmux server; without it, the counters of every scenario that did not end in
`quit()` were silently lost.

`make e2e` runs it hermetically (`e2e/run.sh`): MinIO on a tmpfs and the builder image (`packaging/Dockerfile`: Go, tmux and the modules, all pinned) on a private compose network with no published ports, the tree mounted read-only; containers, network and volumes are removed afterwards, pass or fail. The tests are split over `E2E_SHARDS` runners (4 by default). Run from the host against an endpoint you already have, it needs Go and tmux; without `S3DUCK_TEST_ENDPOINT` it skips.

Because the tags hide them from `go build ./...`, CI runs `go vet -tags integration ./...` and `go vet -tags e2e ./...` in the fast job as well, so neither suite can silently stop compiling between the slower runs.

CI ([.github/workflows/ci.yml](../.github/workflows/ci.yml)) calls the same make targets, so a local run and a CI run are the same container: `make check` (gofmt, the three `go vet` passes, `staticcheck`, the build and the race-enabled tests), `make test-integration` (with `-race`), `make e2e`, and the full release build. A `v*` tag runs [release.yml](../.github/workflows/release.yml), which builds the artifacts and `SHA256SUMS`.

---

## Running the tests


```
make test          # unit tests
make test-race     # unit tests with the race detector
make check         # gofmt, vet (all three tag sets), staticcheck, build, race tests
make staticcheck   # staticcheck alone, at the version go.mod pins
```

They run in the builder image without a network. `NATIVE=1` runs them with the
host's own Go instead.

The unit suite needs no network: it covers the pure functions (planners,
matchers, formatters, parsers) plus a set of guards that assert the code still
matches what is written down — every default key binding appears in the key
column of some hotkey table in [CONFIGURING.md](CONFIGURING.md), the table keys are really bound (cells with
`/` and a short whitelist are skipped, and neither check pairs a key with its
action), every profile field is documented, the `keys.json` example names real actions, every action name
appears in the *Action names* table (and that table names no others), every
backticked `internal/…` or `cmd/…` path the docs name still exists, the version
the app reports matches the one the Makefile and `build-deb.sh` package, the
`.deb` control file still carries the version and installed-size placeholders
both packaging paths substitute, and no confirmation handler in `internal/controller` compares the dialog's button
label to a hand-typed OK literal. The last three exist because each guards
something stated in more than one place that had already drifted once.

What a request looks like on the wire is unit-tested too, against an
`httptest` server standing in for S3: an anonymous profile's requests carry no
`Authorization` header (and a keyed profile's do), its region comes from an
unsigned `HEAD` rather than `GetBucketLocation`, a presigned upload link signs
the host and nothing else, the versioning switch sends the status it says, and
a finished Glacier restore posts its notification through the real check
round. The headless commands run end to end through the real SDK against an
in-memory S3 fake (`internal/headless/fakes3_test.go`): listings, every `cp`
direction with `-r` and `-n`, a key that would escape the download directory,
the read-only and safe-delete guards, and presigned links with their QR code.

Behaviour that can only be observed against a real server lives in a tag-gated
integration suite, in two halves. `internal/model` covers the S3 calls
themselves: that restoring a version *adds* one rather than rewinding, that a
storage-class change preserves metadata, that an uploaded object's stored
Content-Type is the derived one, that a checksum round-trips and a tampered
file is caught, that a multipart object's checksum is not mistaken for a
mismatch, that an upload sends exactly its target list, that a prefix delete
takes the subtree and not the sibling sharing its name stem, that a presigned
link actually fetches, and — for the archive — that an object which disappears
between the listing and its turn is left out and reported while the archive
stays readable.
`internal/controller` covers the flows the app *composes* out of those calls —
a full sync (scan both sides, diff, apply, and confirm the destination mirrors
the source, deletes included) and safe delete's round trip through the trash.
Those are not model calls, so the model suite cannot see them; they are also
where the decisions that can lose data live. It also covers the readers that
only a server can feed honestly: the preview formatter against a real
truncated head, the restore tracker against a real missing-key error, and the
bucket dashboard against real versioning, tags, policy and lifecycle rules.

```
make test-integration     # starts a throwaway MinIO in Docker, runs, tears down
```

To point it at an endpoint you already have:

```
S3DUCK_TEST_ENDPOINT=https://s3.example.com \
S3DUCK_TEST_ACCESS_KEY=... S3DUCK_TEST_SECRET_KEY=... \
make test-integration-run
```

Without `S3DUCK_TEST_ENDPOINT` the integration tests skip, so a tagged run on a
machine with no server is a no-op rather than a failure.

Neither suite presses a key. The end-to-end suite (`e2e/`, build tag `e2e`)
does: it builds the real binary, runs it in a real terminal (a tmux session per
test), types at it, reads the screen back, and then checks what MinIO and the
disk actually hold. Each test gets its own HOME (config, downloads, activity
log), its own tmux server and its own bucket. The scenarios are the ones where
a dialog's answer decides what happens to data:

- browse, download one object, quit — the exit save records the location and
  rewrites nothing else in the profile list
- rename, then undo
- a move answered with *Skip existing*, then undone — file and folder variants;
  the kept source and the kept destination must both survive
- the local pane uploads exactly the highlighted file, or exactly the marked
  ones — never the directory they sit in
- a `config.json` that fails to parse is reported and left byte-for-byte alone
- a folder delete spares the sibling that shares its name stem
- Ctrl+N creates the folder marker
- a local → remote sync with delete-extraneous and an exclude, on a safe-delete
  profile: the mirror matches, the excluded paths survive on both sides, and
  the trash is untouched
- each feature of the 0.11.0 round through its own keys: a gzipped JSON
  preview and its raw toggle, mark-by-pattern then invert then archive (the
  `.tar.gz` is opened and its entries checked), a local diff, the dashboard's
  tag editor (read back from the bucket, not the screen), the restore list,
  and a profile export written to a file
- the inputs that should make a dialog *say* something rather than do it: a
  pattern matching nothing, a regex that does not compile, a file name that is
  really a path, a zero-byte object, a missing local file — and a key or
  profile name that looks like a colour tag, which is what caught the escaping
  bug the round fixed
- each feature of the 0.12.0 round through its own keys or flags: a launch
  argument opening a folder and an object; go-to by URI and by `..`, then copy
  URI; an upload link that a plain unauthenticated `PUT` really writes through
  (and one on an existing key that says it will replace it); a signed `Ctrl+W`
  link that a plain `GET` follows; the versioning switch, read back from the
  server; an anonymous profile made on the options form, checked with `Ctrl+V`
  (which names the private bucket that refuses), browsing a public bucket and
  refused by a private one; a read-only profile refusing the upload link and
  the versioning switch; and a backgrounded download's notification, through
  a stand-in `notify-send` and as raw OSC 777 bytes captured with
  `tmux pipe-pane`
- the versioned-bucket round, against a bucket with versioning on: a deleted
  key found with `, D` and undeleted (and only the marked one); a folder purged
  of every version and marker while the sibling sharing its name stem keeps
  its one; `v` over two marked objects keeping only their current versions; a
  bulk tag edit merged into each object's own tags; and a versioned bucket with
  history deleted from the bucket list, which used to fail with
  BucketNotEmpty — each read back from `ListObjectVersions` or the tag set
- the 0.14.0 round: a filtered listing exported to CSV and parsed back (a key
  with a comma intact); a file moved between panes on two profiles — the
  destination holds it, the source does not, an unmarked neighbour stays; the
  two panes compared through their own profiles; a throttled download
  cancelled part-way, leaving only a hidden partial, then resumed to the
  object byte for byte; and a quit under a running download and upload that
  aborts the upload, keeps a resumable partial, and a restarted app that
  resumes it
- the 0.15.0 round: `n` creating an object through a stand-in `$EDITOR` (and
  refusing an existing key without running it, and creating nothing from an
  empty file); the QR codes of a `Ctrl+W` link and an upload link, compared
  line by line with the code of the link on screen, the upload one then used
  for a real `PUT`; PNG previews in half blocks, and a `.png` that is not one
  falling back to the text preview; `--theme` changing the colours drawn and
  an unknown theme stopping the launch; every headless command against the
  server (stdin upload included); and the preview, picture and QR overlays
  shrinking with the terminal rather than drawing over it
- the 0.16.0 round: headless `stat`, `du`, `find` and `mv` (with `--json`)
  read back from the server, and refused credentials explained in one line;
  headless `sync` one way, two way and from a saved job, with its guards; a
  sync job saved from the form and re-run from `, j`; a two-way sync in the
  TUI sharing its history with the headless one; custom commands in each
  mode, and a broken `commands.json` reported as a warning; the theme
  switcher saving its choice; and an access log previewed as columns
- the 0.18.0 round: marked files moved, batch-renamed and restored from the
  trash as one batch, each with its undo, every key and body read back; and
  an opt-in scale run (`S3DUCK_E2E_SCALE`, with `S3DUCK_E2E_STATS` for a
  counting proxy) driving the same flows past the 1000-key `DeleteObjects`
  limit with an XML-unsafe key among them

```
make e2e                  # everything in Docker: MinIO + the builder image
make e2e E2E_RUN=Undo     # a go test -run pattern
```

`make e2e` is hermetic: MinIO (on a tmpfs) and the runner share a private
compose network with no published ports, the working tree is mounted
read-only, and the containers, network and volumes are removed afterwards, pass
or fail (the builder image is kept as a build cache)
([e2e/docker-compose.yml](../e2e/docker-compose.yml), [e2e/run.sh](../e2e/run.sh)).
To drive an endpoint you already have from the host instead (Go and tmux
needed), set `S3DUCK_TEST_ENDPOINT` and run
`go test -tags e2e -count=1 -v ./e2e/`; `S3DUCK_E2E_BINARY` runs the suite
against a prebuilt binary rather than the working tree — which is how each data
scenario was checked to fail against the code from before the fix it pins.

To see what all three suites reach together, build the binary with coverage
and give every suite one counter directory (a MinIO at
`S3DUCK_TEST_ENDPOINT`; with `GOCOVERDIR` set, the e2e harness quits each app
with `Ctrl+Q` instead of killing it, since a coverage build writes its counters
only on a normal exit):

```
mkdir -p cov/unit cov/e2e
go test -tags integration -cover -coverpkg=./... ./... -args -test.gocoverdir=$PWD/cov/unit
go build -cover -coverpkg=./... -o cov/s3duck ./cmd/s3duck-tui
GOCOVERDIR=$PWD/cov/e2e S3DUCK_E2E_BINARY=$PWD/cov/s3duck go test -tags e2e -count=1 ./e2e/
go tool covdata textfmt -i=cov/unit,cov/e2e -o cov/all.out && go tool cover -func=cov/all.out
```

[CI](../.github/workflows/ci.yml) runs the lint/unit job, the MinIO integration
job, the end-to-end job, and a cross-build matrix covering every platform the
Makefile ships binaries for.

---

## Concurrency model

### Goroutine categories

| Category | What runs there | Notes |
|---|---|---|
| **UI goroutine** | tview event loop, all input handlers, `InputField` / `List` changed and selected callbacks (`SetChangedFunc`, `AddItem`) | The only goroutine allowed to mutate tview widgets directly. A `TextView`'s changed handler is the exception: tview runs it with `go t.changed()`, on a goroutine of its own, which is why the two the app installs (`ui/widgets`) only call `App.Draw`, which tview's documentation for that handler permits |
| **Network goroutines** | `ListBuckets`, `List`, `GetBucketLocation`, upload, download, delete, copy/move, summary | Spawned by the controller; results returned to the UI goroutine through `shell.Do` (see *UI update rule*) |
| **Shell pump** | `shell.pump()` — forwards batched UI closures to tview | One for the app's lifetime, and never the UI goroutine, which is what lets `QueueUpdateDraw`'s wait complete |
| **Refresh goroutine** | `updateList()` — fetches the object map page by page into the pane it started for, then queues a redraw if that pane is still active | Serialised by `refreshMu`; at most one active at a time, and cancellable through `listingState` |
| **Status ticker** | `runStatusTicker()` — recomputes the header's transfer badge / notice | One for the app's lifetime; queues a redraw *only* when the text changed, so an idle app costs a string compare |
| **Restore poller** | `runRestorePoller()` — HEADs the open profile's tracked Glacier restores every `restorePollEvery` (1 minute) | One for the app's lifetime; serialised by `restoreCheckMu` with the on-demand check |

### Mutexes

Most of the state that used to sit behind one controller-wide lock now belongs
to the object that owns it, so the table reads as an inventory of owners rather
than of fields.

It is not a proof that everything else is confined to one goroutine, because it
is not. Background goroutines still read a few controller fields without a
lock: `c.active` and `c.panes` (through `c.pane()`), the `c.view.*` pane-widget
pointers that `swapPane` repoints, and `c.model`, which `Duck` replaces. All of
them are written only on the UI goroutine and read a pointer (or an index) at a
time, so a reader sees the old value or the new one — but that is still a race
in the Go memory model's sense, and it used to be a correctness bug whenever
the value read was the stale one: a listing, a move's bookkeeping or a copy's
source landing in the pane the user had just Tabbed to. Those were fixed by
capturing the pane (and the client) on the UI goroutine before spawning, not by
locking (see *Dual-pane*). The model has the mirror-image gap: `RefreshClient`
replaces its client and region from a navigation goroutine while a transfer
may be using them (not yet fixed). Three short-lived worker pools also lock
locally and are left out of the table: `copyParts` in
`internal/model/copy.go`, `conflictsByHead` in `internal/model/conflicts.go`,
and the cross-profile copy's progress counters in
`internal/controller/crossprofile.go`.

| Mutex | Protects |
|---|---|
| `session.Pane.mu` | One pane's whole world except its history: location (bucket, prefix, local dir), the bucket list, the object map, the per-scope selection sets, filter, `partial`, the pending cursor target and the bucket-row position. Read on the UI goroutine, written by navigation and refresh goroutines. `Enter` writes bucket, prefix and cursor target under one acquisition, so no reader sees the new bucket paired with the old prefix — and the listing reads the location once, through `Loc`, for the same reason. Every setter that changes the location drops the object map listed at the old one (`relocateLocked`), and a listing is stored only through `SetListing`, which refuses it once the pane has moved on: rows resolve through `Lookup` but act in the pane's *current* bucket, so a map that outlived a move to another bucket paired bucket A's rows with bucket B. The history (`session.History`) has no lock: it is touched only on the UI goroutine. |
| `Controller.mu` | `sortBy`/`sortDesc` — the only listing state left on the controller, since ordering is a preference rather than a property of a location. |
| `Controller.refreshMu` | Serialises `updateList()`, so overlapping refreshes can't stack network calls or race on a pane's object map. |
| `Controller.activityMu` | The in-session activity ring, written from every transfer goroutine. |
| `Controller.undoMu` | The one-step undo, written from transfer goroutines and read by `Undo` on the UI goroutine. |
| `listingState.mu` | The in-flight listing's cancel function and its generation, so `Esc` can cancel a listing started by another goroutine — and so a listing that finishes late cannot unregister the one that replaced it. |
| `shell.Shell.mu` | The overlay stack, the pending-closure list and the current toast. |
| `jobs.Queue.mu` / `jobs.Job.mu` | The job list and the header notice; each job's own counters and status, which progress goroutines write while the panel ticker reads. |
| `ops.ledger.mu` | One operation's result as parallel workers report into it. `syncProgress.mu` and the download's `live`-map lock do the same for the in-flight byte counts. |
| `flows.uiReporter.mu` | The progress redraw throttle. |
| `Controller.restoreCheckMu` / `restoreTracker.mu` | One Glacier restore check at a time (poller vs `r` in the panel); the tracked-restore list and its file. |
| `commandTemps.mu` / `tailBuffer.mu` | Custom commands' temp files awaiting cleanup; the captured tail of a command's output. |
| `model.coverage.mu` | A resumable download's written spans, reported by parallel chunk writers. |
| headless `cliReporter.mu` | The headless sync's progress line. |
| `model.rateLimiter.mu` | The token bucket shared by every transfer worker of one `*model.Model` — the open profile's; a cross-profile copy's destination model has its own. |

### UI update rule

While an editor or a command has the terminal, the app keeps running and may
redraw at any time (a transfer reporting progress is enough). tcell's `Show`
never returns on a suspended screen, and holds the lock `Resume` needs, so
`internal/ui/term` wraps the screen in one that draws nothing until it is
resumed. Before that, an edit during a background transfer could hang the app.

Any code that modifies a tview widget **must** run on the UI goroutine. Direct widget calls from a background goroutine are a data race and can corrupt the display. Every off-UI update goes through `shell.Do`; nothing outside `ui/shell` calls `App.QueueUpdateDraw` any more, for the reason below.

~~The mirror-image rule bites more often~~ — **retired in the `ui/shell` refactor.** It used to read: `c.error` and `c.success` are built on `QueueUpdateDraw`, which blocks until the event loop runs the closure, so calling them inline from the UI goroutine froze the app; callers had to write `go c.error(...)` from a button handler and a bare `c.error(...)` from a worker. That cost two shipped freezes (`Upload()` on an empty directory, and the filter box's `SetChangedFunc` calling `renderList` inline).

Nothing outside `ui/shell`'s pump calls `QueueUpdateDraw` any more (the only other route into tview from a background goroutine is `App.Draw`, from the two `TextView` changed handlers above). Every off-UI update goes through **`shell.Do`**, which appends to a pending list and returns — never blocking, from any goroutine including the UI one — while a pump goroutine (never the UI goroutine, so `QueueUpdate`'s wait can always complete) forwards batches to tview. One FIFO for everything preserves the ordering the blocking calls used to get for free, and batching coalesces a burst of progress updates into one draw. `c.error` / `c.success` are now plain calls everywhere.

`c.chooseDir` is still the trap from the other side: it invokes its `onChosen` callback *on* the UI goroutine, so callers update widgets directly there rather than through `shell.Do`.

**Overlays.** There are no hand-written page names any more. `shell.Push` returns a `*shell.Layer` whose page name (`layer-N`) is allocated by the shell and never reused, and `Layer.Close` pops exactly that layer and refocuses whatever is underneath. This replaced 226 hand-written `Pages.AddPage`/`RemovePage` calls over 21 magic strings — `"progress"` alone appeared 72 times and `"modal"` 61, and because `AddPage` *replaces* a page of the same name, any two flows sharing one could destroy each other's overlay (which is what put transient toasts on their own `"modal-msg"` page, and what the comment about `showSummary` focusing a detached modal was guarding against). A flow that drills down — the usage browser, the duplicate finder, the summary graph — passes its layer to the next level, which closes it after pushing its own, so "replace" is now something the code says rather than something a shared string does.

Toasts keep replace-the-previous semantics through `shell.Toast`, which closes the outgoing toast and leaves every other layer alone; `Layer.Close` is idempotent, so a flow that can finish down two paths (a Done button and an Esc capture) needs no coordination. Two more captured invariants: transfer flows capture `c.model` at entry alongside bucket/path (a profile switch swaps `c.model`, and a queued transfer reading it lazily would run against the wrong account — `CheckProfile` now verifies with a throwaway client for the same reason), and `Duck` clears the clipboard and the one-step undo (both carry bucket/key names that would otherwise be replayed against a same-named bucket on the new endpoint). Clearing is not enough on its own for the undo — a backgrounded move can finish after the switch and record an entry anyway — so each entry also records the client its move ran through, and `Undo` refuses it in any other profile ("Nothing to undo in this profile").

---

## Download pipeline

The pipeline itself is `ops.Download` (`internal/ops/download.go`): it knows
nothing about a terminal, depends only on the `Fetcher` / `Checker` / `FS` /
`Gate` ports, and is unit-tested against a fake store. The controller only
resolves the object set (`Download`) and hands it over (`runDownload`);
`flows.Runner` renders the confirmation, the progress modal and the summary.

### Two-phase design

`Download.Run` splits the work into two sequential phases:

Before either phase, and before `ops.Download` exists at all, the controller's `Download` runs folder **resolution** (the recursive `ListObjects` behind a folder selection) in its own goroutine behind a cancellable "Resolving objects..." modal; inline on the UI goroutine it froze the whole TUI for the length of the listing and swallowed its errors. Local paths are derived through `model.SafeLocalPath`, which rejects any key whose cleaned path escapes the destination directory: S3 keys may legally contain `..` segments, and an unchecked `filepath.Join` is the zip-slip pattern (a hostile shared bucket could plant `docs/../../../.bashrc`). Containment is decided with `filepath.Rel` rather than a string-prefix test, which rejected every key when the destination was the working directory (`.`) or a filesystem root.

**Phase 1 — `plan`: overwrite resolution (sequential)**

Walks `Targets` one at a time, handling:
- Directory marker keys (`key/`) — created immediately through the `FS` port; not queued for transfer
- File conflict detection — `FS.Exists` → `rep.Ask(ops.Question{Kind: QOverwrite})` → Overwrite / Skip / Overwrite All / Skip All / Cancel
- Building `[]resolved` — the approved list, each carrying the decision made about it

Overwrite questions are inherently sequential because the reporter blocks the operation's goroutine until the user answers; asking from four workers at once would stack modals. Note what the question *is* here: a value the operation emits, not a call into tview. That inversion is why this package needs no widget handle and can be driven by a scripted reporter in a test.

Phase 1 runs **outside** the transfer gate. It is user-interaction time, not bandwidth, and holding one of the two transfer slots through a pile of overwrite dialogs would stall every other transfer in the app. When nothing survives it — everything skipped, or only directory markers — `Run` returns without queuing for a slot at all, so a cancel while queued cannot report a download that had nothing left to do as cancelled.

An Overwrite decision only sets a flag on the item — **nothing is deleted at prompt time**. The transfer downloads into a temp file beside the target, `<name>.<random>.s3duck-part` (`os.CreateTemp`, then mode 0644; the name part is cut to 120 bytes, since the suffix pushed any valid name past about 232 bytes over the filesystem's 255-byte limit and such objects could not be downloaded at all), and renames it onto the target only after the body is fully on disk. The name is unique per transfer because two keys can land on one local path (`a//b` and `a/b`, or two names differing only in case on a case-insensitive filesystem); with one fixed temp name per target, two workers wrote into the same file and the interleaving was reported as a success. Renaming last means a cancel while the job is still queued (or a failed transfer) leaves every existing file intact; the ledger counts an overwrite on completion, when the file was actually replaced. (Phase 1 used to `os.Remove` at decision time: an "Overwrite All" over 200 files followed by a cancel deleted all 200 and downloaded none.)

**Resume** (`internal/model/resume.go`). From `ResumeMinSize` (8 MiB) up, the
temp file is not random but `partialPaths(target, bucket, key)` — a hidden
sibling named by a hash of bucket and key — with a sidecar recording bucket,
key, ETag, size and `Have`, the bytes from the start that are on disk. The
download is parallel, so its writes land out of order; `coverage` records each
write and `prefix` gives the contiguous run from the start, which is all a
cancel or a failure keeps (the partial is truncated to it, so nothing past it
is ever read back). The next download of that object finds the sidecar, checks
it names this version and size, and fetches `bytes=Have-` into the partial at
offset `Have` (`offsetWriterAt`). Every request of such a download carries
`If-Match` with the ETag: a resumed tail can never come from another version,
and a fresh download of an object replaced half-way fails (412,
`ErrObjectChanged`) instead of being assembled from two; a kept partial whose
version is gone is discarded and the download restarts once. A cancel that
lands after the last range is written is a finished download, not a partial
— the integration suite found that, cancelling a 20 MiB transfer on a local
server that had already delivered every range. A body streamed through
`OpenObject` (headless `cat` and `cp`, archives, image preview, custom
commands) resumes in-stream instead: a connection that breaks mid-body is
picked up with a ranged GET from the byte it broke at, pinned by `If-Match`
to the first response's ETag, up to `openResumeMax` (3) times — the SDK's own
retries end once the headers are in, so before this one cut body failed the
file. Partials are left out of
`WalkDir`, `WalkLocalTree`, `LocalTargets`, the walk-based upload and the
upload browser, so a sync never uploads one nor plans deleting it.

**Phase 2 — `transfer`: parallel download (semaphore pool)**

```
sem = make(chan struct{}, d.workers())   // transfer_workers, default TransferWidth (4, or 8 for small objects)

for each r in todo:
    if ctx.Err() != nil: led.cancel(); break   // checked BEFORE the select
    select { <-ctx.Done → cancel; sem← → acquire slot }
    wg.Add(1)
    go one(r):
        defer wg.Done(); defer <-sem
        live[key] = 0                       // under mu, for the gauge
        Fetcher.DownloadTarget(ctx, ...)
        if Verify: compare the file against the object's checksum
        led.ok(n, overwrote); report()
wg.Wait()
```

The context check before the `select` is not redundant: with a free slot and a dead context both ready, `select` picks at random, so a cancelled run could keep handing out work for several more objects.

Cancellation flow:
1. User clicks Cancel → the Runner's `SetDoneFunc` fires → `cancel()` → ctx cancelled
2. Dispatch stops at the check above and the loop breaks; the modal says "Canceling, please wait..."
3. Running workers see `ctx.Err() != nil` after `DownloadTarget` returns; `DownloadTarget` itself cancels the S3 download and removes its temp file (the target file — old content included — is never touched by a canceled transfer). With a bandwidth cap set, the throttle's sleep answers the same context (`rateLimiter.wait`): one 5 MiB chunk at a low cap owes tens of seconds, and a Cancel used to wait out every worker's sleep while still holding a transfer slot. A cancel that lands during a worker's post-transfer verify counts that file as done and unverified, not as a failure — it is already in place, and a Retry would only download it again
4. `wg.Wait()` drains the workers, so the ledger the Runner reads is complete rather than racing the stragglers

A worker's last step, when the profile asks for it, is the **post-transfer
verify**: the file on disk is re-read and compared against the object's
checksum (or its single-part ETag). A mismatch is counted as a *failure*, not
a success — a silently corrupt local file is the worst of the three possible
outcomes — while an object that cannot be compared at all (a multipart object
whose only checksum is a checksum-of-parts, or none; an SSE-KMS object whose
ETag is not an MD5) is counted separately and disclosed as "not verifiable"
rather than being quietly called verified. The verify reads the file at its
target name, after the rename: a mismatch is reported, but with Overwrite
chosen the previous file has already been replaced by the corrupt one (see
*Known limitations*). The setting is read once, on the UI
goroutine, and carried into the transfer: a profile switch mid-download must
not change the rules a running transfer is playing by.

Whatever failed is kept with its size, so `finish` can stamp the result with a
retry operation covering exactly those objects — a 5 000-object download that
lost twelve to a flaky link costs twelve transfers to finish, not another full
run.

### Progress display (parallel)

`transfer`'s `report` closure is called from every worker concurrently. It:
1. Takes the pool's `mu` to sum `doneBytes` plus the `live` map (bytes moved by transfers that have not finished yet), so the gauge stays honest while four run at once
2. **Releases it before** `rep.Progress(p)` — the reporter forwards to the UI, and holding a lock across that would invite a deadlock with anything the UI goroutine wants
3. Is throttled by the reporter (`drawEvery`, 100 ms), not by the operation: `ops.Reporter` documents throttling as the implementation's job, so no operation has to re-invent it

Displayed format:
```
Download
12 / 47 done
1.2 GiB / 3.4 GiB (35.2%)
4.1 MiB/s · ETA 8:21

file1.txt  report.zip
```

---

## Listing: rendering vs fetching

`updateList()` and `renderList()` are split so the list can re-render without hitting the network:

- **`updateList()`** — takes `refreshMu`, captures the active pane, calls `makeObjectMap(ctx, pane, …)` (network `ListStream` / `ListBuckets`, page by page with a live count and a cancellable context — see *Streamed, cancellable listings*), stores the result in *that* pane, and renders through `renderIfActive`, which draws only if the pane is still the one on screen. Use it whenever the object set changes (navigation, delete, upload, rename, copy/move). For a local pane it reads one directory instead (`makeLocalObjectMap(pane)`), which needs no pagination and no cancellation. Storing into whatever pane was active when the fetch *returned* is what used to put one pane's objects in the other after a Tab mid-listing, where a delete then resolved them against the wrong bucket; a pane that lost focus that way is re-fetched by `swapAndFocus` when it regains it.
- **`renderList()`** — pure re-render from the in-memory `objs` map: applies the active filter and the active sort (`filterSortObjects`, see *Listing order* below), then rebuilds the list widget inside a single `shell.Do` closure. No network. Cheap enough to call on every keystroke.

Every listing (`ListObjectsV2`, `ListObjectVersions`, `ListMultipartUploads`) is sent with `encoding-type=url` and decoded in `model/urlencoding.go`, but only when the response says it was encoded — a backend that ignores the parameter returns raw keys, and unescaping those would corrupt any key with `%` or `+`. XML cannot carry most control characters, so without it a key holding one (an ESC, say) listed as something else (MinIO substitutes U+FFFD) and every GET, copy or delete made with the listed name missed.

## Request economy

Each S3 request is a round trip and, on AWS, a line on the bill (a LIST or PUT costs about twelve GETs or HEADs). The rules the code follows, and the places they were measured against a real MinIO:

- **One listing, not one request per key.** A recursive `cp -n` lists the destination once into a set; `rm -r` deletes exactly what one listing found; the overwrite check HEADs fewer than 12 keys and otherwise lists their common prefix, with a page cap so a big bucket is never listed whole.
- **Bulk deletes.** Marked files in the browser (with safe delete on, their sources once the trash copies are made), undeleting a selection, `rm -r`, and a sync's deletes on S3 go out as `DeleteObjects`, a thousand keys per request (`Model.DeleteKeysEach` reports per key, so a failure still lands on its own row). A folder delete was already batched. The exception is a key XML cannot carry (a control character): a `DeleteObjects` body cannot name it — MinIO read such a batch as a different key and answered success while the object stayed — so `xmlUnsafe` sends those one at a time with `DeleteObject`.
- **Cache what does not change.** A bucket's region is asked once per `Model` (see *S3 compatibility notes*); a bucket picked from the list on screen is not looked up again with `ListBuckets`.
- **Don't ask what the listing told you.** Copies take the listed size (no HEAD to choose single-request or multipart) — a safe delete's trash copies included; downloads take the listed ETag to pin a resumable download (no HEAD); `sync --checksum` hashes only same-size pairs — a size difference already decides — and first compares the ETags the listing carried: the same one on both sides of a bucket-to-bucket sync, a single-part ETag equal to the local file's MD5, or a multipart one that the local file yields under a usual part size (`MatchesMultipartETag`), proves the content is the same. The last is more than a saving: most multipart objects store nothing else to compare, so a large file with only a new timestamp used to be sent again. Only what that leaves open (a changed file, unusual parts, an SSE-KMS object) costs one HEAD (`ChecksumMode` on), and `GetObjectAttributes` is asked only when the HEAD reported no checksum and the ETag is no help. A tree of 30 unchanged files went from 32 requests to 2. A bulk storage-class change or restore skips, without a HEAD, the objects a marked folder's listing showed need nothing. After an edit the bucket dashboard re-reads the edited section (`RefreshBucketConfig`), not all thirteen; `r` reads everything. The version browser stops paging once the listing has moved past the key.
- **Latency-bound work runs in parallel.** Uploads, downloads and headless recursive `cp` run `transfer_workers` objects at once (see *Transfer width*), over connections that are kept: the transport holds `idleConnsPerHost` (40) idle ones, where Go's default of 2 made most of a pool's requests open a new one, with its TCP and TLS handshakes. A folder copy or move runs 8 server-side copies at once, and checksum lookups go 8 at once. Marked files — copied, moved or pasted (`ops.Copy`), batch-renamed, restored from the trash, put in it by a safe delete, or moved back by an undo — go through `Model.TransferFiles` together: 8 copies at once with their listed sizes, a move's sources removed in `DeleteObjects` batches (a cross-profile move's too, at the latest 5 seconds after the first one landed when more keep landing) — even after a cancel, for the files already copied, so a canceled move leaves no file in two places. One by one they cost a HEAD, a copy and a delete each, in sequence. Folders still go one at a time (each is already parallel inside), and a trash restore keeps two copies of one key in order. Bulk edits of a marked set (`ops.Batch`: storage class, Glacier restore requests, metadata and tags) have no bulk form in the S3 API — each object is a HEAD and a copy in place, a tag read and write, or a restore request — so they cannot cost fewer requests; they run `ops.BatchWorkers` (8) objects at once instead of one after another.

Selection toggles (`ToggleSelectCurrent`, `SelectAllVisible`, `ClearSelection`), the live filter and the sort keys call `renderList()` directly, avoiding a redundant `List` round-trip on every Space / `/` / `s` press. `Refresh` (`r`/F5) is the one binding that deliberately goes back to the network via `updateList()`. All cursor/list reads now happen **inside** that closure, on the UI goroutine (this also removed the earlier off-goroutine read of list state).

## In-listing filter

A persistent one-line `InputField` sits under the list (`view.Filter`). `/` focuses it; typing stores the query on the active pane (`Pane.SetFilter`, under the pane's lock) through `SetChangedFunc` and re-renders live; Enter keeps the filter and returns focus to the list; Esc clears it and re-renders (clearing alone suppresses the change handler's render, so for a while Esc emptied the box and left the list filtered). Matching goes through the shared matcher (see *Query syntax* below): plain text is a case-insensitive substring of the object's short display name, `*.log` is a glob, `re:` is a regex, and the mode in force is named in the pane title. The filter is reset on every navigation (`Down` / `Up` / `Profiles`) so it never leaks across folders. `filterSuppress` stops the change handler from re-rendering when the field is cleared programmatically (`SetText` fires `SetChangedFunc` inline on the UI goroutine).

## Recursive search

Ctrl+F prompts for a query, then walks the current prefix recursively (`ListObjectsStream`, no delimiter) on a background goroutine behind a cancellable search modal that reports "scanned N keys, M match(es)". Matching is the shared matcher (text / glob / `re:`), applied **page by page** rather than to one accumulated slice: an all-buckets scan can page through millions of keys, and holding them all only to discard nearly all of them cost memory proportional to the account rather than to the result set. A malformed regex is refused up front here (unlike the live filter, a search is a deliberate one-shot request, and an empty result set would read as "no matches"). Results are capped at `searchMaxResults` (1000), and a cancelled scan reports what it found so far, flagged as truncated. `computeHits` remains the pure, testable form of the same filter. Enter on a result calls `revealKey` (or `jumpTo` when the hit is in another bucket): it clears any active filter, records history, points the active pane at the hit's `parentPrefix` (`c.pane().SetPath`), sets its pending cursor target to the full key (`SetRestoreNext`), and calls `updateList()` — so the browser lands in the containing folder with the object highlighted.

## Dual-pane (addressed panes)

The two-pane (Midnight Commander) layout used to be implemented by **state-swap**: the controller's own per-location fields *were* the active pane, and `panes[inactive]` held the other as a `paneState` snapshot, with `Tab` copying twelve fields each way. That is gone.

A pane is now a `*session.Pane` — one object owning its location, object map, selection sets, filter, partial flag and pending cursor target behind one mutex, plus its history (`session.History`), which has no lock because only the UI goroutine touches it. The controller holds `panes [2]*session.Pane` plus an `active` index, so `swapPane` is `c.active ^= 1` plus repointing `view.List` / `view.Filter` / `view.Header` at the other pane's fixed widgets. Per-location access goes through `c.pane()` (active) and `c.other()` (inactive).

Addressing rather than mirroring is what retired the navigation race — but only where a flow actually holds on to the address. `Down`, `Up`, `jumpTo` and `navigateTo` capture their `*Pane` on the UI goroutine *before* spawning, so the goroutine writes the new location into the pane the user started from no matter what Tab does meanwhile, and they set the whole location in one `Pane.Enter` call under the lock, so no reader can observe a new bucket paired with an old prefix. Every flow that acts on a pane later does the same: `updateList` stores its listing in the pane it started for (see *Listing: rendering vs fetching*), copy/move captures the source pane, bucket and scope before its bucket-list round trip, a cut records its pane in the clipboard so the paste clears marks there, and rename and batch rename capture theirs. Each of those used to read `c.pane()` from its goroutine, and after a Tab the answer was the other pane — a listing stored in the wrong pane, a move copying and deleting same-named keys in the other pane's bucket, marks cleared on the wrong side. `renderList` likewise takes the pending cursor target with `TakeRestoreNext` — one read-and-clear, where two separate calls could straddle a navigation and let one listing consume another's target. What remains unlocked is the reading of `c.active` itself (see *Mutexes*); note too that the navigation flows capture the pane for `Enter` but then call `updateList`, which lists whichever pane is active by the time it starts — after a Tab that is the other one, and the navigated pane is listed when it is next Tabbed back to.

- Both panes' list and filter widgets are wired with the *same* input-capture / changed-func (`listInputCapture`, `wireListChanged`, `wireFilter`); only the focused (active) pane receives events, and the handlers act on the active pane via the `c.view.*` fields.
- `Ctrl+O` (`ToggleDualPane`) rebuilds the root flex (`ShowSinglePane` / `ShowDualPane`), seeds pane 1 with the current location on first open, and focuses it. `swapAndFocus` re-fetches the newly active pane so it reflects changes made from the other pane. Copy/move (`copyOrMove`) defaults its destination to the other pane's bucket+prefix.
- `Profiles` and `Duck` call `resetPanes` to collapse to a clean single pane, so panes never leak across profiles. `resetPanes` also moves focus to pane 0's list: collapsing from the right pane left focus on a list no longer in the layout, and tview then delivers no key at all — overlays included — so only the app-level Ctrl+Q still worked. For the same reason `shell.PushFocus` always focuses the overlay it pushes rather than relying on `Pages` to hand focus on.
- A pane's rows belong to the location they were listed at. Moving a pane drops its object map (`session.Pane` clears it on any change of location), a listing that lands after the pane moved on is refused (`SetListing`), and a failed listing still re-renders, so the screen shows the location the pane is really at — empty — instead of the previous one's rows still resolving against the new bucket.
- The copy/move and sync dialogs arrive after a bucket-list round trip; each captures the client before it and drops its form if the profile was switched meanwhile (`c.model != mdl`), so neither can run one profile's bucket and key names through another's client.
- **Caveat:** two panes on the same profile share one `model`/client, so region is per-client. Two panes in different-region AWS buckets would fight over the client region — the same cross-region limitation already documented below. Same-endpoint (MinIO/Ceph, same-region AWS) is unaffected, and panes on different profiles have a client each.

### Panes on different profiles (`internal/controller/otherprofile.go`)

Each pane carries a `session.Conn` — the client and the profile it was built
from. `c.model` and `c.activeConfig` are kept as the *active* pane's
(`useConnOf`, run by every `swapPane`), so the 80-odd places that read them —
every action, and with them the read-only and safe-delete guards, bookmarks
and the header — follow the pane the user is looking at with no change. What
had to change is the work that outlives a Tab: a goroutine that captured its
pane now reads the client from that pane (`clientFor`) rather than from
`c.model`, which by then may be the other account's — `makeObjectMap`,
`findBucketByName` and the region refreshes in `Down`, `jumpWith` and
`navigateTo`; the flows that read `c.model` from a goroutine (create, summary,
presign, the searches, multipart abort) capture it on entry.

`SetConn` relocates a pane whose client changes: a bucket name means another
bucket on another account, so a location carried over would be read through
the wrong client. `connFor` reuses a pane's client when the same profile is
opened in both, so a copy between them stays server-side; `SameAccount`
compares clients, and only panes on different clients take the streamed path.

Between accounts, Ctrl+Y / Ctrl+T run the cross-profile copy
(`runCrossCopy`, now with a move mode): each object streamed GET-here,
PUT-there, and for a move the source key deleted only after its copy has
landed, the moved folders' markers only when the whole run succeeded. There
is no undo for it. The clipboard records the client it was filled through and
`pasteRefusal` refuses a paste through another; `=` gives the comparison a
`dstModel`, so each side is listed by its own account. `rememberLocation`
records each pane on its own profile — the active pane last, so it wins when
both are on one — and `persistProfiles` saves every profile a pane is on.

## Bandwidth throttle

`model.Config.MaxBytesPerSec` (from the profile) builds a `*rateLimiter` on the `Model`, shared by `progressReader`/`progressWriterAt`, so uploads, sync transfers and the download pool of one profile honor one cap between them, however wide `transfer_workers` makes the pools. It is one limiter per `*model.Model`, not one for the process: each profile open builds a fresh model (and limiter), and a cross-profile copy builds a second model for the destination, whose limiter is separate — the copy is throttled by the source's, on the read side. The pure `throttleStep` is a token bucket (tokens may go negative — the debt is paid by the next refill, which is what prevents over-crediting sleep time); `newRateLimiter(0)` returns nil (unlimited), making the hot path free when throttling is off. The sleep answers the transfer's context (each `progressReader`/`progressWriterAt` carries it), and the read or write then returns the cancellation: a downloader writes a 5 MiB chunk in one `WriteAt` and an uploader reads a whole part in one `Read`, so at a low cap one call owes tens of seconds, and a Cancel used to wait out every worker's sleep.

## Bookmarks, history, palette, batch rename

- **Bookmarks** live in `Config.Bookmarks` per profile; `jumpTo(bucketName, prefix, selectKey)` navigates like `Down`. `addBookmark` dedups by bucket+prefix.
- **History** is a per-pane `session.History` (back/forward stacks of `session.Visit`, capped at 100). `recordHistory` runs at the start of each user navigation (`Down`/`Up`/`jumpTo`/`revealKey`, and the local pane's own in/out); `HistoryBack`/`HistoryForward` drive `navigateTo`, which does *not* record (so it doesn't corrupt the stacks). A `Visit` is a bucket and a prefix only, with no local directory, so in a local pane back/forward just re-lists the directory it is in.
- **Command palette** filters the `paletteActions` registry with a case-insensitive subsequence match (`filterActions`); the chosen action runs on the active pane. The registry is rebuilt per invocation rather than being a package-level table, so an entry whose wording depends on state can say which way it will go (the local-pane toggle labels itself *open* or *close*).
- **Batch rename** resolves marked items through the pure `planBatchRename` (which applies `applyRenamePattern` and rejects `/`, duplicates, and targets that would clobber another selected item's source), then runs `MoveKeys` per item behind a progress modal.

## Background transfer queue

Download/upload progress used to live in a blocking modal. Now each transfer is a `jobs.Job` (kind/desc/status/totals/done counts, its own `cancel`, guarded by a per-job mutex), registered by `flows.Runner` for every operation it drives. The progress modal gains a **Background** button: pressing it calls `job.SetBackgrounded()` and closes the modal's layer, so the transfer keeps running headless while you browse; the runner's reporter (`flows.uiReporter.Progress`) updates the job always and the modal only when the job is not `IsBackgrounded()` (and not cancelling), and a backgrounded job gets no summary modal. The transfers panel (`t`, in `ui/screens`) is a `tview.List` re-rendered by a 300 ms ticker from `jobs.Queue.Snapshot()`; `d`/Del cancels the selected job's context, `c` clears finished. `screens.TransferRow` is pure (takes `elapsed`) for testing; its row text is escaped, since `[failed]` is a tview tag and an unescaped status vanished, leaving a failed or cancelled job looking like a finished one, and every state but *running* names itself where the rate would be.

A job waiting for a transfer slot reads *queued*: `ops.Reserve` tells a reporter that implements `ops.QueueReporter` when the wait starts and ends, and the runner's reporter sets the job's status and says on the modal why nothing is moving. The rate and ETA are measured from the first byte-phase sample rather than from launch, so time spent queued or answering overwrite prompts does not dilute them.

`Queue.Finish` runs on the UI goroutine, inside the same closure that decides between the summary and the background path, so it is serialised with the Background button: run from the operation's goroutine, a Background press landing between the two got neither the summary (the modal was gone) nor the notice and bell (Finish had seen a foreground job). A backgrounded job never shows the summary, so its Retry and Export buttons never appear; its failures are written to the activity log instead (up to 200 lines).

A finished job is announced rather than left to be discovered — see
*Background transfer notices*.

Concurrency: **download overwrite resolution stays foreground** (`ops.Download`'s phase 1, `plan`, asks through `rep.Ask`, which the controller's `askOverwrite` renders and blocks on), then `jobs.Queue` — a buffered channel of capacity 2, taken through `ops.Reserve` — gates the byte-transfer phase so at most two transfers push bytes at once; bandwidth is still capped per profile by the model's limiter (see *Bandwidth throttle*). Trade-off: two downloads started while one is mid-Phase-1 could show overlapping overwrite modals (minor, not data loss).

## Clipboard, undo, activity log

- **Clipboard** (`clip`): `y`/`x` fill it (copy/cut) from the marked/highlighted set via pure `clipItems`; `p` pastes into the current location. `ops.Copy` takes an explicit source bucket, so paste works from the clipboard's origin bucket (cross-bucket). A fill also records the pane it was made in (whose marks a cut-paste clears) and a generation number, so a backgrounded cut-paste that finishes late consumes its own cut and not one yanked while it ran.
- **Undo** (`lastUndo`, guarded by `undoMu`): the move and rename paths record what they moved as `ops.Transfer`s, and `invertOps` turns them round. One-step; `u` confirms, then runs an `ops.PairMove`. Copy/delete are not undoable. `OnMoved` hands back only what *actually* moved: a failed item never reaches an undo entry, and neither does a file whose destination the user chose to keep. A folder's entry lists the exact destination keys the move wrote (`Transfer.Keys`), and its undo moves only those (`MoveKeysOnly`), so objects the user kept, objects that were in the destination before, and objects added since all stay where they are. A folder that stopped part-way is recorded with the keys that did move. The entry also holds the client the move ran through (see *UI update rule*), and finishing an undo settles only its own entry (`settleUndo`), not one a move recorded while it ran. What an undo could not put back — a failure, or a cancel before it got there — stays on as the entry (`undoRemainder`: "Undo the N unfinished item(s) of …"), so `u` retries exactly that.
- **Activity log**: a capped ring buffer (`appendCapped`, pure) of timestamped entries written by `logActivity` from transfer/copy/move/rename/abort/undo paths; shown newest-first via the palette, and simultaneously appended to a file (see *Persistent activity log and session restore*).

## Listing columns

The browser shows size, modified date and storage class next to the name. It stays a `tview.List` — whose rows are a single string — so the columns are produced by padding rather than by `tview.Table`: switching widgets would mean rewriting every cursor, selection and reveal call site that currently speaks List, for a purely cosmetic gain.

Two measurement rules make it line up. Widths are **display cells, not bytes**: the icons are double-width emoji (📄 is four bytes and two cells) and the names carry colour tags, so padding goes through `tview.TaggedStringWidth` and truncation through `runewidth`. And the name is truncated *before* it is coloured, since a tag would otherwise be counted as visible text.

`planColumns(width)` decides what fits, taking columns in priority order size → date → class and **stopping at the first that doesn't fit** rather than skipping it. That `break` (not `continue`) is what makes the layout monotonic: with a skip, dropping the date would free enough room for the lower-priority class to reappear, so narrowing the pane could *add* a column. Each column is only taken if a readable name (`colMinName`) still remains, so a narrow dual-pane degrades to names alone.

The header line is a `TextView` above each pane's list. Its indent is derived at render time from the difference between the list's and the header's inner rects, rather than hardcoding "one cell for the border" — so it stays aligned whatever decoration either widget grows later. `watchResize` (an `App.SetAfterDrawFunc` hook) re-renders the active pane when its width changes, which covers terminal resizes and dual-pane toggles; it converges after one extra render because that render records the new width.

## Listing order

`filterSortObjects` takes the sort key (`name` / `size` / `date`) and direction alongside the filter. Folders and buckets are always emitted before files whatever the key is, so the listing keeps its navigable shape; the key only orders within each group. Ties (equal sizes, equal timestamps, and every folder pair — folders carry no `Size`/`LastModified`) fall back to **ascending name** in both directions, via the `tie` return of `lessBySortKey`, so reversing the direction can't scramble an otherwise-equal group. The state (`sortBy`/`sortDesc`, guarded by `mu`) is shared by both panes: unlike a filter, an ordering preference is not location-specific. `s` cycles the key, `S` reverses; both call `renderList` only — no network round-trip. `r`/F5 is the explicit `updateList` refresh.

## Delete

`Delete` resolves its targets the same way copy/move/rename do — the marked set, falling back to the highlighted item — so the destructive operation is no longer the odd one out that ignored multi-select. Buckets are still single-target (they can't be marked; selection scope only exists inside a bucket).

Because a folder target is a prefix delete, the confirmation must state its cost: a scan goroutine runs `ListObjects` per folder/bucket target, filling in `objects`/`bytes`, behind a cancellable "Calculating delete size..." modal. `deleteConfirmText` (pure) renders the totals and names up to 6 targets. A target whose scan failed is counted separately and disclosed — the totals are never silently short. `runDelete` then deletes sequentially behind a **cancellable** progress modal (a folder delete lists recursively before it removes anything, so it is long enough to want out of; cancelling stops before the next target and reports what already went), collecting failures into an `opResult` instead of aborting — so the report can offer *Retry failed* — and drops each deleted name from the selection set as it goes. A bucket target is emptied first (`EmptyBucket`) — S3 only deletes empty buckets, and the confirm has already promised the objects go; on a *versioned* bucket old versions survive and the bucket delete still fails (see the limitations table). When the profile enables safe delete, each non-bucket target is diverted through `trashTarget` instead of being removed (see *Trash*).

## Overwrite confirmation for remote writes

Downloads have always prompted before replacing a local file; the remote side
silently destroyed whatever sat at the destination. Rename onto an existing
name, copy into a folder holding same-named objects, paste, upload — all of it
clobbered without a word, and undo only moved the *new* object back, so the
overwritten content was simply gone. Every copy, move, rename, batch rename,
paste, upload and trash restore now goes through `confirmOverwrites` first
(cross-profile copy asks the same question from its own goroutine, below);
the writes that deliberately do not are listed at the end of this section.

- **What would be written.** `PlannedCopyKeys` expands each item into the exact
  destination keys, running the same `planFolderCopy`/`remapKey` mapping
  `CopyKeys` uses — so the list in the dialog is not an approximation of what
  the transfer would do, it is the same computation. It also refuses a folder
  copy whose destination keys would land on the source's own objects
  (`checkSelfOverlap`), so that error arrives before the prompt rather than
  after it. Upload skips the listing entirely: `PrepareUpload` (or, from a
  local pane, `LocalTargets`) already knows every key, and the upload sends
  exactly that list. Folder markers are left out of an upload's scan
  (`overwriteCandidates`): a zero-byte marker replaces no content, and probing
  a `/` key reports everything already under that folder as a conflict.
- **What already exists.** `model.Conflicts` answers per key, and picks the
  cheaper question. Folder candidates get a `MaxKeys=1` listing each — "is
  anything under this prefix" is the whole question, and enumerating the prefix
  would be the same answer at arbitrary cost. Plain keys (`conflictingFiles`)
  take the cheapest answer that stays bounded however big the destination is.
  Fewer than `conflictHeadLimit` (12) are probed with concurrent `HeadObject`s,
  so a one-key rename never lists a folder that could hold a million objects —
  and from about twelve keys one listing page is cheaper than the HEADs on AWS,
  where a LIST is billed like twelve of them. A larger batch lists the keys'
  longest common prefix once (a copied folder's destination subtree, a batch of
  renamed names sharing a stem) and intersects. Every listing is capped at the
  pages the keys could fill plus two (`conflictListPages`): past that the prefix
  holds far more than the candidates — the bucket root, a parent full of other
  folders — and the scan moves on to one delimited listing per parent folder of
  just the names' stem, capped the same way, then HEADs for whatever no listing
  answered. The scan used to list the candidates' common prefix in full past 32
  keys, so renaming a few dozen files at the root of a large bucket listed the
  whole bucket, and a rename inside a folder listed every subfolder under it.
- **The decision.** Overwrite / Skip existing / Cancel, where "Skip existing"
  appears only when it would leave something to do (skipping every candidate
  is Cancel with extra steps). The chosen skip set is a set of *destination
  keys*, threaded into `CopyKeys`/`MoveKeys` and the upload's target filter,
  which is why a partial skip inside a folder copy works per object rather
  than dropping the folder — and it is kept with any undo entry the move
  records, so the undo leaves the kept objects alone too.
- **A skipped move keeps its source.** `copyKeysTracked` reports only what it
  actually copied and `MoveKeys` deletes exactly that, so skipping a
  destination can never delete the source that was not written anywhere.
  The same holds when a folder move stops part-way — a copy that failed
  after its retries, or a cancel: the sources that copied are removed (on a
  context of their own, so a cancel cannot strand them) and the move still
  reports the failure. Leaving them put every copied object in two places,
  and a re-run copied the whole folder again; on a flaky link a large folder
  never finished moving. Now a re-run carries on with what is left.
- **A failed check blocks the write.** A destination that cannot be inspected
  is not one that may be silently overwritten. This is also why `isNotFound`
  is generous: a HEAD response carries no body for the SDK to parse an error
  shape from, so MinIO answers a missing key with an *untyped* API error —
  reading that as a real failure would have made every rename and copy on that
  backend refuse to run (the integration suite caught exactly this).

Reporting changed with it: the copy/move summary counts objects written, not
items processed, and names how many existing objects were kept. "OK: 2" for a
run that wrote one object and skipped another was the kind of lie this whole
feature exists to remove. The same care applies to an upload, which drops the
skipped targets *before* the totals are taken — leaving them in made a skipped
upload finish at 60% with an index counting files it never sent. And a rename
or batch-rename operation whose objects were all kept records no undo entry:
its destination does not exist, so undoing it could only fail.

The check is a snapshot, not a lock. An object that appears at the destination
between the scan and the write is still overwritten silently — S3 offers no
transaction to close that window, and the download flow has always had the same
gap.

Restoring from the trash goes through it too, and has to: a restore writes
back to the key the object was deleted from, which is exactly the key most
likely to have been written again since. Declining leaves that item in the
trash — `MoveKeys` deletes only what it copied — and the report counts it as
skipped rather than restored.

Two paths deliberately stay unprompted: **sync**, whose mandatory dry-run plan
already lists every update before anything moves, and **undo**, which has its
own confirmation and restores objects to where they were moments ago — while
leaving alone whatever the original move skipped. Nor do the **in-place
rewrites** — a metadata save, a storage-class change, a version restore, an
editor save — which write back the key they just read; the editor's save has
its own lost-update guard instead (see *Edit in $EDITOR*). Creating a folder,
an empty-directory upload and a move into the trash write markers or
time-stamped keys and are not scanned either.

Cross-profile copy does prompt, but asks from inside its transfer goroutine
(`askOverwriteBlocking`) because only there are its folders expanded — the
same channel-blocking shape the download flow's `askOverwrite` uses. That
callback is called on *every* exit including Esc: a path that returned without
deciding would hang the goroutine forever.

## Large copies (over 5 GiB)

A single-request `CopyObject` is capped at 5 GiB by S3, and every server-side
copy in the app went through one: copy, move, rename, storage-class change,
metadata save, version restore. Past that size they simply failed, and a folder
move aborted midway leaving a half-populated destination. `runCopy` now picks
the path by size, and `copySpec` describes a copy in enough detail to run it
either way.

The two paths are not interchangeable, which is the whole difficulty:
`CopyObject` inherits the source's metadata and tags for free (COPY
directives), while `CreateMultipartUpload` starts a *bare* object. So the
multipart path HEADs the source and re-applies content type, cache control,
disposition/encoding/language, Expires, the website redirect, user metadata
and tags explicitly. (A metadata save is a replace-copy on either path, and it
sends the same set: Content-Language, Expires and the redirect are not
editable, but a replace discards every header it does not send, so it carries
them through.) Storage class is handled the other way round — set only when
explicitly asked — so both paths agree: a plain copy lands in STANDARD either
way, which is what S3 gives a copy that names no class, and a class change
still lands where it was told. That includes every move, rename, trash and
restore: a `STANDARD_IA` object comes back from the trash as STANDARD, and an
archived (GLACIER / DEEP_ARCHIVE) one cannot be copied at all until it is
restored (see *Known limitations*).

- **Encryption is chosen, not inherited.** A copy that sends no SSE headers
  gets the *destination bucket's* default, not the source's encryption — so
  every copy up to 5 GiB used to drop the profile's SSE (failing outright
  under a bucket policy that requires the header) and re-encrypt an SSE-KMS
  object under the bucket default. `copyEncryption` decides it for both paths:
  the profile's SSE whenever it names one; otherwise, for a copy within one
  bucket, the source's SSE and KMS key when a HEAD of the source is at hand;
  otherwise nothing, i.e. the destination bucket's default. A cross-bucket
  copy deliberately takes that default (S3's own rule, and it does not depend
  on the source's KMS key being usable over there); so does a sized copy from a
  listing or a plan, which skipped the HEAD.
- **No additional checksum on the multipart path.** An upload that declares a
  checksum algorithm must send a checksum with every part, and `UploadPartCopy`
  has no way to send one: MinIO refuses each part and AWS the completion, so
  with `checksum_algo` set every copy above the threshold used to fail.
  `CreateMultipartUpload` is therefore sent without one, and a copy above
  5 GiB carries no additional checksum — verification then reports it as not
  verifiable rather than pretending. Single-request copies do send the
  profile's algorithm.
- **Sizes come from listings, not extra round trips.** `CopyObjectSized` takes
  the size the caller already has (`ListObjects` for a folder copy, the sync
  plan for a remote→remote run). Only a copy whose size nobody knew — a
  single-object `CopyObject`, a storage-class change, a version restore — pays
  a `HeadObject` up front, because there is genuinely nothing to go on; the
  multipart path HEADs anyway for the attributes it must re-apply, unless a
  metadata save has supplied them.
- **Part planning is pure.** `planCopyParts` splits the source into contiguous
  ranges; only the last may fall under S3's 5 MiB minimum, which is exactly
  what S3 permits. `copyPartSize` grows the part beyond the configured 512 MiB
  when a source would otherwise need more than 10,000 parts, so a 5 TiB object
  plans instead of failing.
- **Parts copy concurrently** (4 workers): the bytes move inside S3, so this
  costs no local bandwidth and turns a per-512-MiB round-trip series into
  something bounded. The first error cancels the rest — none of them are worth
  finishing — and the upload is aborted so orphaned parts do not accrue
  charges. That abort runs on a fresh context: on a cancelled copy the original
  is already dead and the cleanup would be dropped.
- **Tags are re-applied on every multipart copy**, including a metadata save:
  `CopyObject` carries them along whatever else it does (TaggingDirective
  defaults to COPY even under MetadataDirective=REPLACE), so anything less
  would make a large metadata save silently drop an object's tags. They are
  read from the source *version* being copied, which matters for a version
  restore. Fetching them is best-effort — tagging is optional on S3-compatible
  backends, and failing a 100 GiB copy because `GetObjectTagging` is
  unimplemented is the worse trade, the same degradation the metadata editor
  makes.
- **A failed upload is always aborted**, whether a part failed or the
  completion did. Either way the upload stays open and its parts keep accruing
  storage charges until a lifecycle rule reaps them.

`MultipartCopyThreshold` and `MultipartCopyPartSize` are variables rather than
constants so the integration suite can exercise the path for real on a 6 MiB
object. The proof it ran is the destination's ETag: a multipart object's ETag
carries a `-<partcount>` suffix that a single `CopyObject` could never produce.

## Credentials

`model.Config.SessionToken` feeds `credentials.NewStaticCredentialsProvider`'s third argument, which was previously hard-coded to `""` — that omission made every form of temporary credential (assume-role, SSO, MFA) unusable regardless of what the user pasted into the profile form. Static keys are only one of the two credential paths now; the other, and the better answer for anything temporary, is *Credentials, delegated* below.

`internal/config/awsshared.go` reads `~/.aws/credentials` and `~/.aws/config` (honoring `AWS_SHARED_CREDENTIALS_FILE` / `AWS_CONFIG_FILE`) with a small pure INI parser rather than the SDK's shared-config loader, so the profile list, the merge precedence (credentials file wins) and the `[profile x]` vs `[x]` section naming are all directly testable. Being hand-written, it has to accept what the SDK's reader accepts: a section header ends at the first `]`, so `[prod] # careful` is still prod (requiring `]` to be the last character left that header unrecognised and merged prod's keys into the section above — importing *that* profile then authenticated as prod), and a `#` or `;` preceded by whitespace starts an inline comment that is stripped from the value (`stripInlineComment`). Profiles that delegate rather than carry keys (`sso_session`, `role_arn`, `credential_process`) are recognised by `AWSProfile.Delegates` and imported as **delegating** s3duck profiles — the SDK resolves them on every use, which is also what keeps them refreshed (see *Credentials, delegated* below). Only a profile with neither keys nor a delegation mechanism is listed with the reason it cannot be imported. `Ctrl+I` on the profiles screen imports the selected one as `aws-<name>`, de-duplicated by `uniqueProfileName`.

## Sync

`Sync` (Ctrl+E) mirrors in one of three directions: a local directory up to the current bucket+prefix, that prefix down to a local directory, or the current prefix across to another bucket+prefix on the same endpoint. (A `~` in the local directory is expanded as everywhere else a directory is typed; left alone it named a directory literally called `~`, which a download sync then created.) It is the only operation that can both overwrite and delete, so the flow is always **scan → dry-run plan → explicit Apply**; there is no way to run it unreviewed.

- **Spec.** A run is described by one `syncer.Spec` (direction + local dir + source and destination bucket/prefix). Introducing it replaced a growing parameter list: the local↔remote flows only ever needed one bucket, but a remote↔remote run needs two, and threading both through every function is where mistakes would have lived. `syncer.Collect` is the single place that knows which side comes from where.
- **Collect.** `model.WalkLocal` walks the local root into `SyncEntry{Rel, Size, Mod}` (regular files only — a directory has no counterpart to compare against); `model.ListRemoteEntries` does the same from a paginated `ListObjects`, skipping folder-marker keys. Both sides key on a slash-separated path relative to their root, so they compare directly. `Collect` then applies the run's **exclude patterns** (`ApplyExcludes`, matcher syntax) *before* anything else looks at the entries — an excluded path is invisible to the planner, so a delete-extraneous run cannot decide it is extraneous. That protection is why every pattern is compiled when the form is read and one that does not compile stops the run: an invalid `re:` used to match nothing, which put the very path it was meant to protect into the delete plan. The profile's trash prefix is dropped from the remote side(s) the same way (`DropTrash`): it is the app's own bookkeeping, and a delete-extraneous sync of the bucket root used to plan — and run, as real deletes — the removal of everything in the trash. Finally, when asked, `Collect` fills each side's `Sum` for the paths present on both (`fillSums`).
- **Plan.** `syncer.Plan(src, dst, del)` is pure. When both sides carry a checksum with the same algorithm, that decides it: equal sums mean no transfer whatever the timestamps say, different sums mean a transfer whatever the sizes say. Otherwise a file transfers when it is missing at the destination, when the sizes differ, or when the sizes match but the source is newer by more than `syncer.ModTolerance` (2s, absorbing clock skew and coarse filesystem/S3 timestamp granularity). A zero timestamp on either side degrades to a size-only comparison rather than forcing a transfer. Deletes are emitted **only** when the flag is set. Output is ordered creates → updates → deletes, each group by path, so the plan is deterministic and reviewable.
- **Apply.** The plan is handed to `ops.Sync`, which runs through the shared `flows.Runner` like every other transfer — so a sync is cancellable and backgroundable and honours the bandwidth limiter without `runSync` knowing how any of that works. `ops.Sync` sees only `SyncUnit{Label, Bytes, Delete}` plus an `Apply(ctx, i, onProgress)` closure: it has no idea there are three directions, which is what keeps the barrier and the pool testable without a bucket or a filesystem. Operations run through a **worker pool** (4 wide via `ops.SyncWorkerCount`, never more workers than work, or the profile's `transfer_workers`), in two phases from the pure `ops.SplitSyncPhases`: every write completes before any delete starts, so a run cancelled partway leaves the destination having *gained* the new files but not yet *lost* the old ones — the safer intermediate state. Within a phase the operations are independent by construction (a path is either present at the source or not), so they interleave freely. Per-unit byte counts live in an `inFlight` map keyed by plan index so the displayed total stays correct with several transfers in progress. `internal/syncer` keeps the direction-aware part: `ApplyOp`, which maps plan entry *i* onto `model.UploadFile` (upload to an explicit key — `Model.Upload` derives keys from a local path of its own), `model.DownloadTarget`, `model.CopyObjectSized`, `model.DeleteKey`, or `os.Remove`. Failures are collected, not fatal: one unreadable file doesn't strand the rest, and the retry plan re-runs exactly those units (its `Apply` remaps the new indices back onto the original plan). A *cancel* is not a failure, though: the units in flight when it lands are not ledgered as failed, and the run reports itself cancelled. Ledgering them used to offer a "Retry failed" covering only those few, silently dropping every unit never dispatched and every delete.
- **Remote → remote.** The planner never knew which side was local — it diffs two `[]SyncEntry` — so the third direction needed only a second `ListRemoteEntries` call and one branch in `syncer.ApplyOp`, which issues a server-side copy instead of an upload — `CopyObjectSized`, with the size the plan already carries, so no object costs a `HeadObject` to choose between the single-request and multipart paths. Two consequences worth knowing: a server-side copy moves no bytes through this process, so there is **no progress within an object** — the byte gauge advances by each object's size as its copy is acknowledged; and it inherits the same-endpoint constraint documented below, since both sides go through one client.
- **Safety.** Deletes are skipped entirely when any write failed — a partly-written destination is not the mirror the reviewed plan assumed, so removals are no longer covered by the user's approval. A remote→remote run between overlapping prefixes of the same bucket is rejected up front (`syncer.PrefixesOverlap`): the source listing would include the destination, so src-inside-dst with delete-extraneous would delete the physical source objects, and dst-inside-src re-nests one level per run (`mirror/mirror/…`). `DeleteKey` refuses any key ending in `/`, so a sync delete can never degrade into `Delete`'s recursive prefix removal. Every download op passes `overwrite=true` — the reviewed plan has already decided what may be replaced — and `DownloadTarget` swaps the file atomically (temp + rename) once the body is fully on disk — it used to pre-remove the stale copy, which destroyed the local file even when the transfer then failed. Nor does the download op create directories itself any more: `DownloadTarget` makes the parents only after `SafeLocalPath` has checked the key stays inside the local directory, where an `os.MkdirAll` up front created directories outside it for a hostile `../` key before the write was refused. Two download-direction gaps remain (see *Known limitations*): a non-canonical key such as `a//b.txt` plans as a create of `a//b.txt` *and* a delete of the local `a/b.txt` — the same file, so delete-extraneous removes what the run just downloaded. Symbolic links *below* the local root are resolved by `WalkLocalTree`: a link to a file is listed with its target's size and mtime, while a link to a directory, or one that does not resolve, is reported as opaque, and both sides' entries under it are left out of the comparison (`syncer.DropUnder`) the way an exclude would leave them out — `filepath.Walk` lstats every entry, so such a directory used to read as empty, and a delete-extraneous upload planned deleting every remote copy of its files (a download wrote through the link). The trash is filtered from both sides of a local↔remote run, the local side by the paths it mirrors, except when a side's prefix is itself inside the trash: that is the trash being synced on purpose, and filtering it emptied the side. `WalkLocal` follows a symlinked root (`walkFollowingRoot`): `filepath.Walk` lstats its root, so a symlinked directory used to produce an *empty listing with a nil error* — precisely the partial-listing-taken-as-truth case the doc comment promises can't happen, and with delete-extraneous set it planned deleting the entire destination.

## Object metadata, tags and storage class

S3 has no metadata-update API, so `PutObjectMeta` rewrites an object by copying it **onto itself** with `MetadataDirective=REPLACE`. A replace keeps only what it sends, so everything the HEAD returned rides along explicitly: the storage class (a replace-copy that omits it silently demotes the object to STANDARD), the headers the form does not edit (Content-Language, Expires, the website redirect — all three were dropped before the 2026-10-20 review), and the encryption (see *Large copies*). `SetStorageClass` is the mirror image — it leaves `MetadataDirective` at its COPY default so the existing metadata rides along untouched (verified against MinIO: changing the class preserves Content-Type).

Tags live behind a separate API pair, so the editor fetches both and **writes back only the halves that changed** — a metadata save is a full object copy, far too expensive to do for a tags-only edit. Tagging is optional on S3-compatible backends, so a failing `GetObjectTagging` degrades to "no tags" with a note in the form rather than blocking the editor. Tag limits (10 tags, 128/256 char key/value) are checked client-side so the user gets a precise message instead of a generic `InvalidTag`.

`ParseRestoreStatus` reads the `x-amz-restore` header. It cannot split on commas: the value is quoted and an RFC 1123 expiry date contains commas of its own (`expiry-date="Fri, 21 Dec 2012 00:00:00 GMT"`), so each directive is read up to its closing quote. `IsArchived` deliberately excludes `GLACIER_IR` — instant retrieval needs no restore despite the name.

Both forms are read back with `GetFormItemByLabel` and the exported `widgets.Field*` constants rather than by index. They mix `TextView` rows with inputs, and a positional read returns the wrong widget the moment a row is inserted — the trap the profile form already sprung when the session-token field was added.

## Object versioning

`ListVersions` gives one object's history. `ListObjectVersions` is **prefix**-based, so it also returns every key that merely starts with this one; the exact-key filter is what turns it into a per-object history (verified: a sibling `doc.txt.bak` does not leak into `doc.txt`'s history). Pagination is followed to the end, since a heavily-rewritten object easily exceeds a page. Delete markers are listed alongside real versions rather than filtered out — the marker *is* what makes an object look deleted, and removing it is how you undo that.

`RestoreVersion` copies the chosen version to the top of the history rather than rewinding, which is the only non-destructive way to go back in a versioned bucket; the integration suite confirms the history grows from 3 entries to 4. `DeleteVersion` is the one genuinely destructive action here — it removes the data outright and leaves no delete marker — so it is behind an explicit confirmation that says so. Downloads are saved as `name.<8-char-version>.ext` so several versions can coexist in one directory. `D` diffs the selected version against the current one (`GetVersionContent` for both bodies, then `unifiedDiff`); a delete marker has no body and is refused rather than diffed.

### Purge, deleted objects and bulk edits (`internal/model/purge.go`, `internal/controller/purge.go`, `deleted.go`, `bulk.go`)

On a versioned bucket an ordinary delete removes nothing: it writes a delete
marker on top of the history. So a folder delete freed no storage, and a
bucket could never be emptied — `EmptyBucket` deleted the current objects,
the history survived, and `DeleteBucket` failed with BucketNotEmpty however
often it was asked. The only final removal S3 has is a delete *by version ID*.

- `ListVersionsUnder` streams every version and marker under a prefix (no
  delimiter). A truncated page whose markers do not advance is an error, not
  the end: a purge planned from a listing cut short would report success and
  leave versions behind.
- `SelectPurge` is pure. `PurgeAll` takes everything; `PurgeNoncurrent` keeps
  each key's latest entry — even when that is a marker, so a deleted key stays
  deleted rather than being resurrected by its history disappearing under it.
  For a file it narrows to the exact key, since the listing is prefix-based
  (`x` must not take `x.bak`).
- `DeleteVersions` always sends a version ID — `"null"` included, the ID of an
  object written while versioning was off — because a `DeleteObjects` entry
  without one writes a marker instead. It keeps going past per-version
  refusals (a legal hold, say) and returns them.
- `ops.Purge` runs the planned list through the shared runner in chunks of
  250, so the user gets the same confirmation, progress, Background/Cancel and
  *Retry failed* (exactly the refused versions) as any transfer. The planning
  happens first, because the confirmation is the only place the user sees
  what goes — counts, bytes, markers — and that it is final whatever the
  profile's safe-delete setting.
- `EmptyBucket` is the same purge over the whole bucket, so deleting a bucket
  now works whether or not it was ever versioned (an unversioned object is
  its one `null` version). An endpoint with no `ListObjectVersions` falls back
  to the old current-objects delete. The bucket's delete confirmation says the
  history goes too.

**Deleted objects** (`, D`) are keys whose latest entry is a marker.
`FindDeleted` finds them in one pass of the version listing — a listing
returns each key's entries together — and keeps the newest real version's
size, which is what undelete brings back. They are a view of their own rather
than rows in the browser: nothing there exists as an object, and every browser
action pointed at one (download, copy, preview) could only fail. Undelete
removes the marker and nothing else, so it is as reversible as the delete was.
`openVersions` takes a key rather than a listed row for the same reason — the
version browser now opens on a deleted key.

**Bulk edits.** `m` and `c` with several items marked, or a folder in the
selection, resolve it to object keys (folders expanded, folder markers and the
trash left out) and apply one change per key through `ops.Batch`: an `Apply`
per key, `ops.Unchanged` counted as skipped, failures retried exactly. The
metadata form cannot show values to overwrite — the objects differ — so every
field says what to change and blank means "keep each object's own";
`bulkMetaEdit.applyMeta` / `applyTags` merge into each object's set, metadata
keys are lower-cased as S3 stores them (or every pass reads as a change), and
merged tags past S3's 10 are refused before anything is sent. A tags-only
edit makes no metadata rewrite, which would be a full copy of every object.
`v` with several marked is the purge.

**Buckets by name.** A key scoped to some buckets is often refused
`ListBuckets`. `findBucketByName` then takes a named bucket at its word, as
for an anonymous profile — the first request inside says whether it is
readable — and the bucket screen lists `knownBuckets` (the last location,
bookmarks, public buckets) marked partial, or, with none, says how to open one
by name.

## Duplicate finder

`D` lists the current prefix recursively and groups objects by **(size, ETag)** — the strongest content signal S3 offers without downloading. For single-part uploads the ETag is the body's MD5, so a match means identical content; multipart ETags depend on the part split, so identical files uploaded differently won't group — a missed duplicate, never a false positive (and size is the second factor guarding against multipart-ETag collisions). The help line discloses this. `ObjectChecksum` (see *Integrity*) was expected to close that blind spot, and it does so only partly: a multipart object's stored checksum is a checksum-of-parts, as dependent on the split as its ETag, so a deep scan over stored checksums would only help where both copies carry a whole-object checksum of the same algorithm (SSE-KMS objects written in one request, say, whose ETags differ although their content does not). Closing it fully means hashing content, which is a download per candidate. ETag quotes are normalized because some backends omit them.

`findDuplicates` is pure: groups sort by wasted bytes descending (the first group frees the most), members oldest-first — the oldest copy is the likeliest original and is marked `*`, making everything after it a natural deletion candidate. The browser is two `tview.List` views, each its own pushed layer that replaces the previous level: groups → members, with Enter revealing a copy via `revealKey` and `d` deleting it behind a confirm. The delete is a delete like any other: on a safe-delete profile it goes through the trash (`trashTarget`), and the confirm says which of the two it will be ("moved to the trash" / "deleted permanently"). Deleting updates the group through the pure `dropDupMember`, which also answers the question the view must not get wrong: after a dissolve, the same index denotes the *next* group, so only an explicit "did this group survive" result prevents teleporting the user into an unrelated group's members with the same `d`-to-delete binding. The surgery runs on the UI goroutine (the list's handlers read the same slice), and only the delete round trip happens in the goroutine — behind a wait modal that holds focus until it returns. The list used to stay live during it, and a second `d` on the last other copy was confirmed against a count, "1 other copy remains", that the first delete was about to make false. The scan's bucket, prefix and client are captured at entry, per the transfer-capture rule.

## Edit in $EDITOR

`e` loads a small object into memory (`GetObjectContent`, 1 MiB cap enforced against both the reported length and the actual body — a lying backend must not balloon the process), sniffs for NUL bytes with git's binary heuristic, writes a 0600 temp file, and hands the terminal to `$EDITOR` (→ `$VISUAL` → `vi`) via `Application.Suspend` — which takes the app's own locks and is safe to call from the download goroutine. On a changed file the body is written back with `PutBytes`, which carries what the GET reported: Content-Type, Cache-Control, Content-Disposition/Encoding/Language, user metadata, the storage class (omitting it would demote to STANDARD — the same trap `PutObjectMeta` guards), and the tag set (fetched only when the GET reported a `TagCount`, so tag-less backends are never asked). It is a fresh PUT rather than a copy, so it is not quite everything: Expires and the website redirect are not carried, and the encryption is the profile's choice (or the bucket default), not the source object's own SSE-KMS key. An unchanged file uploads nothing.

Saving is guarded against the **lost update**: the ETag captured at download time is compared (HEAD) against the object's current ETag just before the PUT — the editor may sit open for minutes while a backgrounded sync rewrites the key. The guard fails closed: a HEAD that fails (the object was deleted meanwhile, or the request errored) is a version the user never saw just as much as a changed ETag is, and saving anyway used to recreate or overwrite the key. On a mismatch, a failed HEAD, and any upload failure, the save is refused and the temp file is *kept*, with its path in the error, so the user's edit is never destroyed along with the conflict. The one case that still saves without a comparison is an object whose GET returned no ETag at all — there is nothing to compare against. A HEAD-compare rather than `If-Match`: conditional-PUT support is spotty across S3-compatible backends, and a narrowed race window with universal compatibility beats an atomic guard that only works on AWS.

## New object from $EDITOR (`internal/controller/newobject.go`)

`n` is `e`'s create-only twin and shares its editor plumbing (`editorCommand`, `tempSuffix`, `runEditor`). The key is asked first, so the temp file carries the right extension and the editor its syntax. Two HEADs bracket the editor: one before it opens (an existing key is refused there — `e` is the way to change it — rather than after the user has written something), and one before the PUT, because the editor may sit open for minutes. Both treat anything but *found* / *not found* as a refusal (`keyFree`): creating blind on a failed check could replace an object the HEAD failed to see. Like the editor's lost-update guard this is a narrowed window, not an atomic `If-None-Match`, for the same compatibility reason. A refusal or failed upload after the editor ran keeps the temp file and names it. The PUT is `PutBytes` with an empty `ObjectContent`, so `applyPutForKey` derives the Content-Type from the key and the profile's SSE and checksum apply — the same as an upload. An empty file creates nothing.

## QR codes (`internal/qrterm`, `internal/controller/qrcode.go`)

A link made over SSH has nowhere to go: the clipboard is the local machine's. `showLink` copies the link as before and then offers it as a QR code. `qrterm` encodes with `rsc.io/qr`, Medium error correction when it fits in the same symbol as Low (free robustness) and Low otherwise — a presigned link with an SSO session token is over 1.5 KB. Two modules share a cell through `▀`/`▄`/`█`, which keeps the code square, with a 2-module quiet zone (the standard's 4 does not fit a long link on an ordinary terminal; phones read 2). The colours are written as RGB (`[#000000:#ffffff]`), not as names, so a theme — which remaps names — can never invert it, and the headless form uses explicit ANSI black on bright white for the same reason. A code that does not fit is refused with the size it needs (`qrFit`): a cut-off code scans as nothing. The size is named for the terminal, frame chrome included (`widgets.Chrome`), so a window enlarged to it is enough. For the same reason, an open code whose overlay the terminal shrinks below it is swapped for a notice (`qrView`) and comes back when the window grows.

## Image preview (`internal/imgterm`, `internal/controller/imagepreview.go`)

`P` routes an object to the image path by its name, or — after the usual head read — by the Content-Type the server reported. An image cannot be drawn from its head, so it is fetched whole through `OpenObject` with a 32 MiB cap, and `Decode` reads the header (`image.DecodeConfig`) before any pixel is allocated, refusing more than 50 megapixels: a tiny PNG can declare 100 000 × 100 000.

A file whose name or type said "image" but that no decoder recognises (`image.ErrFormat`: a `.png` holding text, an `image/png` that is HTML) falls back to the text / hexdump preview; one that is an image but broken is reported.

The overlay fills the page area as it is at each draw (`pushRaw`), not a size fixed when it opened. Every centred modal follows the same rule now: `centerModal` treats its size as a ceiling re-applied at each draw, so an overlay opened on a big terminal stays inside a smaller one with its border, rather than drawing over the header.

Inside the TUI an `imageBox` primitive draws half blocks — the upper pixel as `▀`'s foreground, the lower as its background, in RGB — and refits on every size change. Downscaling is a box average (`Resize`): a photo into a pane is a 30–50× reduction, where point or bilinear sampling shimmers. Transparency is composited onto mid grey, which reads as "nothing" against dark and light pictures alike.

`f` uses a real graphics protocol: Kitty (PNG in 4 KiB chunks, `q=2` so the terminal does not answer on stdin, placed in a cell box), iTerm2 (OSC 1337, `preserveAspectRatio`), or Sixel (a fixed 6×6×6 cube, run-length encoded, no dithering). Those are escape sequences the cell model knows nothing about, so the TUI is suspended while one is on screen, as for the editor. The protocol is detected from what the terminal announces (`TERM`, `TERM_PROGRAM`, `KITTY_WINDOW_ID`, `KONSOLE_VERSION`, `WT_SESSION`) — a query round-trip is impossible while the TUI owns stdin — and is *none* under tmux or screen, which swallow graphics without passthrough; `S3DUCK_IMAGE_PROTOCOL` overrides. Sixel is the one protocol in pixels, so it needs the cell size: `CellPixels` asks `TIOCGWINSZ` on Unix and falls back to 10×20.

## Themes (`internal/ui/theme`, `internal/controller/themes.go`)

The app names colours in three ways — tview's `Styles`, widget colours set in code, and some two hundred inline tags (`[white]`, `[red]`) — and every one of them is one of the sixteen named terminal colours. A theme is therefore a palette, not a style sheet: a map from those names to what to draw, applied by a `tcell.Screen` wrapper (`theme.Screen`) that rewrites each cell's style in `SetContent`, `Fill` and `SetStyle`. Nothing that draws knows a theme exists, and a widget added later is themed without a change. `Clear` is overridden to fill with the themed background, since tcell's own clears to the default style.

tview reads cells back (`GetContent`) and redraws them, so a style may pass through the map twice; every target is resolved to RGB or `ColorDefault` and never to another name, which makes the second pass a no-op. RGB colours are not names, so pictures and QR codes are left alone. The screen is always wrapped (`theme.NewScreen`) so the theme can be swapped while running (`SetTheme`, an atomic pointer read on every cell); the identity theme passes styles through untouched and clears with tcell's own `Clear`, so the default path draws what it always did. The screen is handed to tview (`SetScreen`, which initialises it) just before `Run`.

`--theme` / `S3DUCK_THEME` name a built-in and skip `theme.json`, so the flag always means what it says; otherwise the file names the base and overrides colours. An unknown explicit name is a usage error (exit 2, checked in `ValidateLaunch`); everything wrong in the file is a startup warning and the usable part still applies — the keymap's rule.

The switcher (`, T`, `ChooseTheme`) previews the highlighted built-in as the cursor moves — `theme.Named` lays `theme.json`'s colour overrides over it, so a user's tweaks survive the switch — Enter keeps it for the run, `s` saves it with `theme.SaveChoice` (patches only the `"theme"` key, writes through a temp file and rename, and refuses to touch a file it cannot parse), Esc restores the theme the dialog opened with.

## Custom commands (`internal/usercmd`, `internal/controller/commands.go`)

`commands.json` is parsed by `usercmd`, which knows nothing of tview or S3: `Load` returns the usable commands and a warning per bad one (the keymap's rule), `Expand` substitutes placeholders, `Env` builds the `S3DUCK_*` variables. Every substituted value is quoted for the shell that runs it (`'…'` for `/bin/sh -c`, `"…"` for `cmd /C`), so a key with spaces, quotes or `$(…)` is one inert argument; a template cannot opt out. `${VAR}` and anything not a lowercase word in braces is left alone, so shell syntax keeps working. Singular placeholders need exactly one target; the plural ones expand to every marked item.

The controller binds each command to an action id `cmd:N` through the ordinary keymap (`bindCommands`), so a command key is just another binding: it shows in `Ctrl+H`, a clash with a built-in is a warning and the command wins. `RunCommand` probes the template first (refusing `{url}`/`{local}` on folders before any work), then presigns and downloads only what the template uses, into a per-run temp directory removed on exit. *terminal* mode suspends the app (`App.Suspend`) from a goroutine, as the editor does; *background* keeps a tail of stderr for the failure toast; *output* caps at 1 MiB. Credentials go into the environment only with `"credentials": true`: a command that does not need the secret never sees it.

Workers behind a cancellable wait end through `finishWait`, which reads whether the user cancelled *before* releasing the context and hands that answer to the UI callback. The first version read `ctx.Err()` inside the queued callback, after the worker's own deferred `cancel()`, so it always looked cancelled: an *output* command's result and any `{url}` / `{local}` fetch error were silently dropped. The e2e run on a remote host caught it; `TestFinishWaitReportsCancellationAsOfTheWorkersEnd` pins it. The startup warning dialog is also named after the file at fault (`startupWarningsTitle`), since it said "Keymap" for a broken `commands.json`.

## Sync engine and saved jobs (`internal/syncer`, `internal/controller/syncjobs.go`, `internal/headless/sync.go`)

Sync used to live in the controller: the scan (`collectSides`), the planners, `applySyncOp` and the two-way base were methods or helpers beside the form. A headless `sync` could not reach any of it without importing tview, so it moved, whole and with its tests, to `internal/syncer`; the controller keeps the form, the plan preview and the hand-off to its runner. `syncer.Spec` is the old `syncSpec` with exported fields; `Collect`, `Plan`, `PlanTwoWay` and `ApplyOp` are the old functions; `Operation` and `TwoWayOperation` build the `ops.Sync` both front ends run — the TUI through its runner (job queue, progress modal, retry), the command line by calling `Run` with a stderr reporter and no gate. No sync rule differs between the two, and a two-way pair has one base file whichever ran it (`StatePath` hashes the profile name, the absolute local directory and `bucket/prefix/`).

A saved job is the sync form's answers under a name, stored per profile in `config.json` (`sync_jobs`, written through `WriteConfig` as bookmarks are). `syncer.Job` and `JobSpec` convert between a spec and a job; `JobSpec` validates exactly as the form does (direction, buckets, exclude patterns, overlapping prefixes), so a hand-edited job the form would refuse is refused when run. The form's *Save job…* stores the current answers; `, j` lists the jobs (Enter previews one with Apply, Del removes it) and the palette has an entry per job. In the TUI a job always previews first, as the form does; on the command line `sync --job NAME` applies directly and `--dry-run` prints the plan — the convention of every other sync tool, and what cron needs.

The command line adds one guard the TUI does not: a run that may delete objects on a safe-delete profile needs `--permanent`, as `rm` does, because sync's deletions are real ones and a script is never shown the plan first.

## Two-way sync (`internal/syncer/twoway.go`)

A one-way sync needs only the two sides; a two-way one also needs to know what they looked like when they last agreed, or it cannot tell an edit from a stale copy, or a deletion from a creation. That record — per path: local size and mtime, remote size, mtime and ETag — is the *base*, stored per (profile, absolute local dir, remote) under the state directory. `syncer.PlanTwoWay` is pure: for each path it classifies each side against the base as unchanged / changed / created / deleted (remote changes by ETag, which a rewrite always moves; local ones by size + mtime) and picks the op from the decision table; a change on both sides is a conflict unless the contents match, and the policy settles it or leaves it listed. With delete-extraneous off a deletion is undone by copying the survivor back, so nothing is lost silently. A first run has no base: one-sided paths are copied, matching ones (by size, or checksum when the form asks) are recorded, and nothing is deleted.

The plan runs through the same `ops.Sync` as a one-way sync, each op carrying its direction. `ops.Sync` gained an `After` hook, run once with the result (on a non-cancelled context) and reported as a *sync state* failure if it errors: there `syncer.TwoWayOperation`'s hook rescans both sides (`Collect`) and `NextBase` records only paths that ended in agreement. A failed copy, a conflict left alone, or a delete the writes-then-deletes barrier skipped keeps its old base entry, so the next run sees the same difference again rather than mistaking it for a settled state.

## AccessDenied explained (`internal/model/explain.go`)

`ExplainAuth` turns an SDK error into an `AuthProblem` when it is one: the error code (AccessDenied, a bare 403 HEAD, InvalidAccessKeyId, SignatureDoesNotMatch, ExpiredToken, RequestTimeTooSkewed, SSO expiry…), the IAM actions the failed operation needs (a table from SDK operation name; `ListObjectsV2` → `s3:ListBucket`), and what AWS's detailed message says when there is one (`User: … is not authorized to perform: … on resource: … because no … policy allows …`), from which the cause is named. The caller comes from `sts:GetCallerIdentity`, once per model and only on AWS endpoints with credentials — a MinIO server has no STS and an anonymous profile no identity. The controller fetches it off the UI goroutine before the error toast opens; the headless commands use the same parser for their one-line reason without the STS call.

## Log preview (`internal/controller/previewlogs.go`)

Before the format switch, the preview tries the log formats on text and JSON bodies: a line classifier (S3 server access, ALB, combined/common) over a tokenizer that understands quoted and bracketed fields, CloudFront by its `#Fields:` header, CloudTrail by streaming `Records` with a `json.Decoder` so a ranged (cut) body still shows the records that arrived. The first line picks the format; later lines that do not parse as it are counted in the label, not hidden. The table goes through the CSV preview's `renderTable`, and `r` shows the raw text as before.

## Headless inspection (`internal/headless/inspect.go`)

`stat`, `du` and `find`, and `mv` beside them. `--json` writes JSON Lines for listings (`ls`, `find`) so a pipe can start before the listing ends, and one document for `stat` and `du`. `find --name` uses `internal/match`, the same matcher as the TUI's filter — it moved out of the controller so the headless package need not import tview. `mv` is `MoveKeys` (copy, then delete each source), refuses read-only profiles, and with `-n` leaves both the destination and its source alone when the destination exists.

## Headless commands (`internal/headless`, `internal/profile`)

`s3duck-tui CMD …` with `CMD` first (`ls`, `cat`, `cp`, `mv`, `rm`, `presign`, `stat`, `du`, `find`, `sync`) runs without the TUI. The word cannot be mistaken for the TUI's location argument, which is always an `s3://` URI, and `cli.Parse` points a misplaced one back to the front. The command list is `cli.Subcommands`, which `headless.Commands` reuses, so the two cannot drift. Profile selection and the profile-to-connection mapping moved out of the controller into `internal/profile` (`Resolve`, `ModelConfig`) so the two front ends cannot drift — the class of bug that once left cross-profile copies unthrottled. Every write goes through the model calls the TUI uses (`UploadFile`, `CopyObjectSized`, `DeleteKey` / `Delete`), so Content-Type detection, SSE, checksums and the throttle apply unchanged, and the read-only flag is checked before each writing command. Safe delete is not reimplemented: `rm` on a trash profile refuses without `--permanent`, because a script that believed its deletes were recoverable would be worse off than one told they are not.

Downloads go through a hidden temp file in the target directory, renamed only when complete. A recursive download checks every key's tail with `safeRel`: keys are arbitrary, and `../../.bashrc` is a legal one. A recursive copy carries on past a failed item and exits 1 at the end with the count. Data goes to stdout and progress to stderr, so `cat` and `cp … -` pipe cleanly, and `cp - s3://…` uploads stdin (`UploadReader`: 16 MiB parts, so a stream of unknown length reaches 156 GiB inside the 10 000-part limit; the key must be spelled out). `ls` of a location that holds nothing exits 1, as `aws s3 ls` does, so a script can test for a key; an empty bucket and an empty folder (its marker object) do not. S3 failures are printed by meaning — `explain` swaps the SDK's `operation error … RequestID … HostID` text for `no such object`, `no such bucket`, `access denied` or the code and message, keeping the URI the command wrapped around it. Status 2 is a usage mistake, as for the TUI's flags; a Ctrl-C is reported as `interrupted` with status 130 (128 + SIGINT), not as the `context canceled` of whatever call it cut short. A recursive upload walks regular files only and names each symlink or special file it skips, so a copy that left something out does not look complete. The tests drive `Run` against `fakes3_test.go`, an in-memory path-style S3 that the real SDK talks to (including `aws-chunked` upload bodies); anything it does not implement answers 501, so a command that starts using a new call fails there rather than passing against nothing.

## Cross-profile copy

`>` copies the marked set to a bucket in a different profile. `model.CrossCopy` streams each object through this process — a GET from the source client feeds a multipart PUT on an independent destination client — which is the only copy that works across *endpoints*; server-side `CopyObject` requires both buckets behind one endpoint. The content headers (Content-Type, Cache-Control, Content-Disposition/Encoding/Language), user metadata and tags ride along from the source; the **storage class deliberately does not** — class names are not portable across providers (STANDARD_IA would fail the whole PUT on a backend that doesn't know it), so the destination's default applies. The source bandwidth limiter throttles the read side (bounding the whole pipe), and the destination uploader carries the standard retryer. The flow is profile → bucket → prefix, then a cancellable, backgroundable transfer job; folders expand to concrete objects with `crossDstKey` keeping the tail relative to the source location, so a copied folder keeps its name and structure. Item sizes are captured at entry on the UI goroutine (the listing they came from may be gone by transfer time), the source client is captured alongside them, and both expansion-error paths tear the progress modal down before reporting. The source is never modified, and the destination's region is resolved fail-safe (`RefreshClient`) before the transfer.

## Pane comparison

`=` diffs the two dual-pane locations and shows the result read-only. It is the same `syncer.Plan` the sync preview uses — deliberately, so the two can never disagree about what counts as a difference — run with `del=true` so entries present only on the right are reported as well, and with both sides' timestamps cleared (`syncer.WithoutMtimes`): a comparison must be symmetric even though the planner is directional, and the planner flags a same-size file only when the *source* is newer, so a newer copy on the right used to compare as identical. `syncer.ComparePlanText` re-words the three kinds (`left-only` / `differs` / `right-only`) because a comparison has no notion of creating or deleting, and states plainly that only names and sizes were compared. `showPlan` is shared with the sync preview and simply omits the Apply button when there is nothing to apply.

## Bucket config & multipart

`model.BucketConfig` (`internal/model/bucketconfig.go`) reads every section the dashboard shows — region, versioning, default encryption, object lock, public access block, tags, policy, lifecycle, CORS, website, replication, event notifications, access logging — as thirteen independent requests run at once, so the dashboard opens in one round trip's time rather than thirteen; it takes a context, and the dashboard reads it behind a cancellable wait.

Each section is a `ConfigItem` with a `ConfigState`, because "none", "this server does not do that" and "you may not look" are different answers. `classifyConfigErr` sorts a failure by the call's own *unset* codes (`NoSuchBucketPolicy`, `NoSuchCORSConfiguration`, `ServerSideEncryptionConfigurationNotFoundError`, …), then not-implemented (`NotImplemented`, HTTP 501/405 — what MinIO and Ceph answer for website, logging and public access block), then denied (`AccessDenied`, 403); anything else is shown as an error with its text. The old reader turned *every* failure into the section's default, which is how an AccessDenied read as "Versioning: off" — stated as a fact about a bucket nobody had looked at.

The summaries are pure functions over the SDK types (`summarizeLifecycle`, `summarizeReplication`, …), tested without an endpoint. The policy is shown whole, indented: who may do what *is* the content, and a count of statements alone cannot be audited.

The tag editor (`t` on the dashboard) is the one write. `PutBucketTagging` replaces the whole set and S3 refuses keys with the `aws:` prefix, so a bucket that carries system tags (CloudFormation stamps `aws:cloudformation:*`) cannot have its set rewritten without losing them; the editor refuses to open there rather than drop them. An empty set is a `DeleteBucketTagging`, since S3 refuses an empty `PutBucketTagging`. Limits: 50 tags per bucket (an object allows 10), 128/256-character keys/values.

`ListMultipartUploads`/`AbortMultipartUpload` surface and clean orphaned upload parts (one page — the first 1 000 uploads — which is usually ample for cleanup; note that "abort all" cannot tell an orphan from an upload this app is still running). Both act on the current bucket, from the leader key (`, b` and `, m`) or the palette.

## Selection scoping

Multi-select state is keyed by `bucket:path` so selections survive navigation in and out of subfolders:

```go
selectedByScope["my-bucket:photos/2024/"] = {"vacation.jpg": true, "trip.mp4": true}
```

The map is per pane, and the scope key comes from the pane's location (`session.Pane.ScopeKey`). A local pane keys its own scope as `local:<directory>` (`session.LocalScopeKey`): sharing the empty scope with the buckets screen would leak marks between the two.

`session.Pane.mu` guards `selectedByScope` because selections are read by input handlers (UI goroutine) and cleared by post-download/move cleanup (network goroutines) — which is also why a move's cleanup clears the marks of the pane captured when it started rather than of whichever pane is active when it ends.

---

## Object identity

`objKey(o)` produces the unique key used in the `objs` map, selection sets, and list secondary text:
- **Buckets**: `*o.Key` (the bucket name)
- **Files / Folders**: `*o.FullPath` (the full S3 prefix, e.g. `photos/2024/vacation.jpg`)

Using `FullPath` avoids collisions between a file `"x"` and a folder `"x/"` at the same prefix level. A **local** pane's entries reuse the same struct with `FullPath` set to the absolute filesystem path — directories keeping a trailing separator — so the same rule holds there and every selection, filter and column path works unchanged.

---

## Configuration

Profiles are stored in `~/.config/s3duck-tui/config.json` (mode `0600`), created on first run, or in the file `--config` names — which must exist: a missing default is created, a missing `--config` is a typo and is refused before the TUI starts. Each profile is a `Config` struct serialised as JSON:

```json
{
  "name":         "minio-local",
  "base_url":     "https://s3.example.com",
  "region":       "us-east-1",
  "access_key":   "AKIA...",
  "secret_key":   "plaintext — file is 0600 but not encrypted",
  "session_token": "plaintext, optional — static temporary credentials only",
  "ignore_ssl":   false,
  "download_dir": "~/Downloads/s3",
  "max_bytes_per_sec": 0,
  "bookmarks":    [{"name": "photos/2024/", "bucket": "photos", "prefix": "2024/"}],

  "aws_profile":      "sso-dev",
  "secret_store":     "keyring",
  "secret_cmd":       "",
  "proxy":           "http://proxy.corp:3128",
  "ca_bundle":        "~/certs/corp-ca.pem",
  "addressing":       "path",
  "request_payer":     false,
  "dualstack":        false,
  "accelerate":       false,
  "anonymous":        false,
  "public_buckets":   ["noaa-ghcn-pds"],
  "read_only":        false,
  "no_mime_detect":   false,
  "sse":              "",
  "sse_kms_key_id":   "",
  "checksum_algo":    "CRC32C",
  "verify_downloads": true,
  "transfer_workers": 0,
  "trash":            false,
  "trash_prefix":     "",
  "last_bucket":      "reports",
  "last_prefix":      "2026/",
  "sync_jobs": [
    {"name": "site", "direction": "upload", "local": "~/site", "bucket": "www", "prefix": "",
     "delete": true, "checksum": false, "exclude": [".git"]},
    {"name": "dr", "direction": "remote", "bucket": "data", "prefix": "",
     "dst_bucket": "data-dr", "dst_prefix": "mirror/"},
    {"name": "notes", "direction": "two-way", "local": "~/notes", "bucket": "me", "prefix": "notes/",
     "conflicts": "newer"}
  ]
}
```

`sync_jobs` are saved sync runs (see *Sync engine and saved jobs*):
`"direction"` is `"upload"`, `"download"`, `"remote"` or `"two-way"`;
`"bucket"` / `"prefix"` are the remote side the form was opened on (the
source of a download or a remote copy, the destination otherwise);
`"dst_bucket"` / `"dst_prefix"` the remote copy's destination; `"local"` the
directory (`~` allowed); `"delete"`, `"checksum"`, `"exclude"` and
`"conflicts"` the form's other fields.

The second group — all but `last_bucket` / `last_prefix`, which are recorded
automatically (see *Persistent activity log and session restore*) — is edited
on its own form (`o` on the profiles screen) rather
than on the connection form: tview's `Form` does not scroll, and the
connection form is already as tall as a small terminal can show. Splitting by
*kind* — how to reach the storage, versus how this app should behave against
it — also keeps each form readable. Every field is optional and omitted when
unset, so a config file written by an older build loads unchanged; note that
`no_mime_detect` is stored inverted for exactly that reason, so an existing
profile gets content-type derivation *on* rather than off.

Two kinds of save write the file, and they are deliberately different. An
explicit edit (create, edit, copy or delete a profile, its options, its
bookmarks) rewrites the whole list through `WriteConfig`: a temp file renamed
over the original, so a crash mid-write cannot leave a partial file. If the
last load failed, the unreadable original is moved aside first — to
`config.json.bak`, or the first free `.bak.1`, `.bak.2`, … when that exists, so
a second corruption can never overwrite the first backup — and the load error
is cleared only once that rename succeeded. The save the app makes on its own,
the last location, goes through `SaveLocation` instead and never rewrites the
list (see *Persistent activity log and session restore*).

`secret_key` and `session_token` are stored in plaintext, in a file with `0600` permissions (owner-readable only), unless the profile says otherwise:

- `secret_cmd` runs the user's command (`internal/profile/secret.go`) when the client first needs its keys. It is an `aws.CredentialsProvider` behind the SDK's credentials cache, so a JSON reply with `expires` is refreshed about a minute before it runs out. The command is split by `usercmd.Split` and run without a shell; an error quotes its stderr and never its stdout.
- `secret_store: "keyring"` reads the key from the OS store (`internal/profile/keyring.go`) through the program the platform ships — `secret-tool`, `security`, PowerShell — because a library would bring cgo or D-Bus into the static builds. Secrets go to those programs on stdin, never as an argument other users could see in `ps`. The macOS and Windows backends are not covered by the automated tests.

Moving a key is two-phase (`profile.PrepareSecret`): it is written to the new place, or the new command is proven to work, then the config is saved, and only then is it removed from the old place. A failure in between leaves the key in both places rather than in neither. Everything that uses the keys asks the client for them (`Model.CurrentCredentials`), not the profile's fields, which may be empty.

Three more files, all optional — `keys.json` beside it, the other two under the state directory (they stay there even with `--config`):

| Path | Written by | Purpose |
|---|---|---|
| `~/.config/s3duck-tui/keys.json` | the user | Rebinds any action; see *Keymap*. Never written by the app. |
| `$XDG_STATE_HOME/s3duck-tui/activity.log` (`~/.local/state/…` when unset) | the app | Append-only operation log, mode 0600, rotated once at 2 MiB; see *Persistent activity log*. |
| `$XDG_STATE_HOME/s3duck-tui/restores.json` | the app | The Glacier restores being waited on, per profile; see *Glacier restore tracker*. Rewritten whole (temp file + rename) on every change; an unreadable one starts the list empty. |

---

## S3 compatibility notes

### Region handling

A profile opens (`NewModel` → `GetConfig`) with a custom endpoint resolver over its `base_url`, `HostnameImmutable: true` so the SDK never rewrites the URL, and the profile's region as the signing region.

A `Model` keeps one client per region (`internal/model/clients.go`), all sharing the profile's HTTP connections and credentials, and remembers which region each bucket is in. On every bucket entry — `Down` from the bucket list, `jumpTo`, `navigateTo` — and for every endpoint, not only AWS, `RefreshClient` asks `GetBucketLocation` for the bucket's region and normalizes legacy constraint values (`""` → us-east-1, `"EU"` → eu-west-1). The answer is cached for the life of the `Model`, and every call about a bucket goes through the client for its region. For a `base_url` containing `amazonaws.com` that client uses the SDK's own regional endpoint rather than `base_url`, which is what avoids redirect loops; for any other endpoint only the signing region differs.

If the lookup fails, nothing is recorded, the bucket's calls keep using the profile's region, and the navigation shows a "Failed to resolve bucket region" toast before carrying on. A backend that does not implement `GetBucketLocation` therefore shows it on every bucket entry.

There used to be a single client, re-pointed at each bucket as it was entered. Anything aimed at another bucket (a copy's destination, a tracked restore, a new bucket) was then sent to whichever region was visited last.

### Prefix normalization

Turning a browsing path into an S3 prefix (slash-separate it, and append a trailing `/` unless it is the bucket root) was open-coded in five places. It now lives in one exported helper, `model.NormalizePrefix`, used by `SafeLocalPath` (and through it `DownloadTarget` and the download verify), `PrepareUpload`, `ListRemoteEntries` and the sync form, the copy/move destination and the undo's skip mapping, the local-pane upload, `showSummaryModalFor`, the usage browser (`usage.go`), the duplicate finder (`duplicates.go`) and the cross-profile copy (`crossprofile.go`). Consolidating also fixed a latent bug on the copy/move destination field: a user typing a bare `/` used to produce keys with a leading slash. That rule — a bare `/` is the root — belongs to *typed* prefixes only, so it lives in `model.NormalizeTypedPrefix`, used by the three destination fields (copy/move, sync, cross-profile copy). For a browsing path `/` is a real prefix: keys that begin with a slash list under a folder named `/`, and `NormalizePrefix` reading it as the root sent an upload, a sync or a delete-extraneous plan started inside that folder to the whole bucket. One residue: a destination field pre-filled from a pane that is inside `/` reads that `/` as the root too.

### HTTP timeouts

The shared client uses **per-phase** timeouts (dial 10s, TLS 10s, first response byte 30s) rather than `http.Client.Timeout`. The whole-request form spans the body too, so with 5 MiB parts any link slower than ~1.4 Mbit/s would have every part killed mid-transfer and retried into a hard failure — and the bandwidth throttle, which sleeps inside the download's body-read path, could trigger the same thing on a fast link. Hung connections are still bounded; a healthy transfer may take as long as it takes.

### Folder markers

S3 has no real directories. The app follows the S3 convention:
- A folder is a common prefix returned by `ListObjectsV2` with `Delimiter=/`
- An empty folder is represented by a zero-byte object whose key ends with `/`
- Download preserves the tree via `os.MkdirAll` for marker keys
- Upload creates marker objects for empty local directories

### Delete

`model.Delete` handles both files and folder prefixes. For folders it calls `ListObjects` (no delimiter, full recursive listing) then batches `DeleteObjects` in pages of 1000, which is the S3 API maximum.

---

## Overlay sizing (0.9.0)

Every modal is centred by `centerModal(p, width, height)` at a size its caller
picks, which is fine for forms — they know how tall they are — and wrong for
anything whose content grows. The hotkey panel outgrew its hard-coded 44 rows
and the last six bindings became unreachable: the panel was also closing on
*any* key, so the `TextView` underneath it (scrollable by default in tview)
never saw an arrow key.

`View.ModalClamped` shrinks a requested size to what the terminal can actually
show, using `View.ContentSize()` — the terminal size cached by a
`SetBeforeDrawFunc` hook, minus six rows of `Frame` chrome (a blank line plus
the version line at the top, the hotkey line plus a blank line at the bottom,
and one `Frame` header/footer row on each side). tview's `Application` exposes
no size getter in this version, hence the hook rather than a direct query.

The hotkey panel is then a `Flex` of the scrolling `TextView` plus a one-line
footer, sized `lines + 3` and clamped. Its *body* for the browser screen is
generated from the live keymap (`keymap.helpLines()`), so the panel describes
the keys as bound rather than as once written down; the profiles screen keeps
its static list, whose keys are not configurable. Word wrap is **off** inside it: the text
is written to fit the panel width, and wrapping a two-column key/description
list only ever folded descriptions back to column zero. The footer is drawn
straight to the screen with `tview.Print` from a `SetDrawFunc`, because it
reports the scroll offset — which is only final after the list above has drawn,
and drawing it directly means there is no widget state to mutate mid-draw. It
names the scroll keys and, when the list does not fit, which lines are showing;
a clipped list with no footer looked complete, which is how its tail went
unnoticed. Closing is explicit: Esc/Enter/Tab through `SetDoneFunc`, plus `q`
and Ctrl+H, with every other key falling through to the text view.

`internal/ui/widgets` got its first test file with this: `scrollHint` and the clamp
arithmetic are pure, and the panel itself is rendered onto a `tcell`
SimulationScreen at 80x20 and driven with real key events, which is what pins
"the tail is reachable" rather than "the constructor was called correctly".

## Content type, encryption and checksums on write (`internal/model/write.go`)

Everything this app creates used to be born `application/octet-stream`:
neither `Upload` nor `UploadFile` set `ContentType`, and the s3manager
uploader does not sniff one. Every *other* path is meticulous about carrying
the header around — `CopyObject` inherits it, the multipart copy re-applies
it, `CrossCopy` forwards it, `PutBytes` preserves it — so the only place a
wrong type could enter was the one place an object is first written. The
symptom is invisible until something serves the bucket over HTTP, and the only
remedy (the metadata editor) costs a full server-side copy per object.

`WriteOptions` now travels on the `Model` (built from the profile by
`modelConfigFor`, the single place a stored profile becomes a connection) and
is applied at every creation point: the upload path (`UploadFile`, which
`UploadTargets` and sync go through), `PutBytes`, folder markers, every
server-side copy, and the destination side of a cross-profile copy. It decides
three things — the derived Content-Type, the server-side encryption, and the
additional checksum — though not all three everywhere. A copy keeps the
source's Content-Type rather than deriving one. Its encryption follows
`copyEncryption` (the profile's, else on a same-bucket copy the source's,
else the destination bucket's default; see *Large copies*), which since the
2026-10-20 review covers single-request copies too — they used to send no SSE
at all. And the checksum algorithm goes on a single-request copy but never on
a multipart one, because `UploadPartCopy` cannot send the per-part checksums
such an upload would then require.

- **The MIME table is explicit before it is systemic.** `mimeTable` is
  consulted before `mime.TypeByExtension`, because that function reads
  `/etc/mime.types`: absent in a scratch container, and different between
  distributions, which would make an object's type depend on the machine that
  uploaded it.
- **An extension beats a sniff**, and a sniff is only used for extensionless
  files (`README`, `Makefile`) — a `.csv` sniffs as `text/plain` and a `.svg`
  as `text/xml`. And only for a *local file*: a body that is not one — an
  editor save, a cross-profile stream — is typed from its key's name alone
  (`applyPutForKey`), because the sniff opens its argument as a path, and
  handed a key it read whatever local file shared the name (or blocked on one
  naming a FIFO).
- **A sniff that lands on octet-stream reports nothing.** Saying nothing lets
  the server apply its own default, which keeps a re-upload of the same file
  from *changing* an object's type.
- **An input that already carries a type keeps it.** A copy or an edit knows
  the object's real type; `applyPut` only fills a gap.
- **Folder markers are encrypted but not typed.** A profile whose bucket policy
  requires SSE would otherwise fail folder creation.

## Integrity (`internal/model/checksum.go`)

The ETag is only an MD5 for single-part uploads that are not SSE-KMS
encrypted; a multipart ETag is a hash of part hashes with a `-N` suffix, so it
depends on the part size the uploader happened to use, and an SSE-KMS object's
ETag is not a hash of its content at all. That limited three separate
features — the **post-transfer verify**, the **duplicate finder** (identical
files uploaded with different part sizes never group) and **sync**, which had
no content comparison — and S3's additional checksums were adopted to close
all three.

A checksum on an object written in one request is a whole-object hash: that
gives sync a real content comparison and makes an SSE-KMS object verifiable.
The checksum of a *multipart* upload is usually a checksum of the parts'
checksums, which like the ETag depends on the part split, so the duplicate
finder's blind spot stays open (such checksums agree only when the parts split
alike). Multipart *copies* carry no additional checksum at all (see *Large
copies*).

A download can still be checked against one (`internal/model/composite.go`),
because the split can be found out: S3 lists the parts with their sizes when
the object has part checksums, and otherwise the size of the first part gives
the rest. The local file is hashed part by part the same way and the result
compared, against the stored checksum or against the `-N` ETag. An object that
declares its multipart checksum to cover the whole (`FULL_OBJECT`, as CRC64NVME
always does) is compared directly. The verify report names the method. What
is left is reported as not verifiable: a split that cannot be determined, or an
SSE-KMS object without an additional checksum.

`ObjectChecksum` reads the stored checksum through `GetObjectAttributes` —
the only API that reports one — and falls back to a `HeadObject` ETag when a
backend does not implement it, so an unsupported endpoint yields "nothing to
compare" rather than an error. `VerifyLocalFile` prefers a whole-object
checksum, falls back to the ETag for single-part objects, and refuses to
compare a *composite* checksum against a whole-file hash: that false alarm
would be worse than no answer. Recognising one is the subtle part:
`GetObjectAttributes` reports a multipart object's checksum-of-parts *without*
the `-N` suffix HeadObject shows, so the value alone cannot tell, and looking
for a `-` in a base64 value never matched — every multipart download made with
a checksum verified as a MISMATCH. The multipart ETag decides it instead
(`isMultipartETag`). That rule is conservative: a multipart object carrying a
genuine full-object checksum, which newer AWS clients can write, is reported
unverifiable too. An SSE-KMS ETag is ruled out the same way (`ruleOutKMS`):
when the ETag is the only thing left to compare, one extra HEAD reads the
object's encryption, and an `aws:kms` object is reported as not verifiable,
with that reason (`ChecksumInfo.KMSETag`), instead of as corrupt. A size
difference is reported on its own because "1.2 GiB vs 900 MiB" says more than
a hash mismatch.

`LocalChecksum` encodes as S3 does — base64 for the additional checksums, hex
for MD5, which is only ever compared against an ETag — and CRC32C uses the
Castagnoli polynomial, which is the whole difference from CRC32 and the
easiest thing to get silently wrong (there is a test that pins it).

Sync's checksum mode fills `SyncEntry.Sum` as `"ALGO:VALUE"` for the paths
present on *both* sides only (a path missing at the destination is already a
create; hashing it would be work for no decision). `syncer.Plan` compares sums
when both sides carry the same algorithm and falls back to size+mtime
otherwise — which is what closes the two documented holes in the old rule: a
file edited in place to the same length is now seen, and a download-then-upload
no longer re-sends everything because the local mtime is newer. Both only for
objects with a comparable sum (a whole-object checksum, or a plain MD5 ETag):
`RemoteChecksums` leaves out a composite checksum and an SSE-KMS ETag, so
those paths fall back to size+mtime.

## Streamed, cancellable listings (`internal/controller/listing.go`)

`Model.List` paginated to exhaustion on `context.TODO()`. Entering a prefix
holding a hundred thousand keys at one level meant a hundred blocking round
trips that no keypress could interrupt, followed by all hundred thousand rows
landing in the list widget at once — the app looked hung with nothing to do
but kill it.

`ListStream`/`ListObjectsStream` hand each page to a callback with the running
total and stop when it returns false; the context is checked *between* pages as
well as passed into the request, so a cancelled scan stops at the next page
boundary at the latest. `updateList` then:

- reports "listing… N" in the pane title, throttled to 250 ms, writing to the
  **list widget captured before the fetch** — a `Tab` mid-listing must not
  redirect the counter into the other pane;
- stops at `listCap` (20 000) per level and says so;
- treats a cancelled listing as a *partial* result rather than an error: what
  arrived is kept and rendered, because a browsable first slice of a huge
  prefix is far more use than an empty pane. `partial` is per-pane, like the
  object map it describes, and the title discloses it. A page that says it is
  truncated but carries no new continuation token is treated the same way: the
  SDK's paginator just stops there, so the listing calls check for it and
  return `model.ErrTruncatedListing`. The browser keeps what arrived as a
  partial listing; the recursive listing behind delete, empty, sync and the
  scans fails instead, since each of those would take the partial result as
  the whole truth.

The same ctx plumbing reached `ListObjects`, `ListBuckets`, `Delete`,
`EmptyBucket`, `ListRemoteEntries`, `ResolveDownloadObjects` and
`PlannedCopyKeys`. The delete scan, the download resolution, the summary
scan, the usage and duplicate scans, the searches, the sync scan and the pane
comparison all run behind `cancellableWait` modals now and abandon their
listing when cancelled; cancelling the delete *scan* abandons the delete
rather than confirming against half-counted totals. That closes most of the
"cancellation doesn't reach listing phases" hardening item, not all of it:
`PlannedCopyKeys` accepts a context, but its callers — the overwrite pre-scan
behind every copy, move, rename, batch rename and paste, and the trash
restore's — still pass `context.Background()` (as does the conflict probe that
follows), and `confirmOverwrites` shows a plain, uncancellable wait modal while
that listing runs. A handful of short flows (rename, the
metadata and storage-class rewrites, the version actions, the editor) pass
`context.Background()` too; together they are what is left of that item.

What deliberately still runs on `context.TODO()` is the set of bucket-level
calls — `CreateBucket`, `CreateFolder`, `DeleteBucket`, `MakeBucketPublic`,
`GetBucketLocation`, `PresignGetURL`, `ListMultipartUploads`,
`AbortMultipartUpload`. (`BucketConfig` left the list when it grew to thirteen
requests: it now takes a context, and the dashboard's wait can cancel it.) None of them paginates, and each request is bounded by
the transport's per-phase timeouts, so threading a context through them would
add signature churn for no behaviour a user could observe. They are not all
one round trip, though: a public `CreateBucket` makes two (the bucket, then its
policy), and `PresignGetURL` none — it signs locally. `GetConfig`'s
`LoadDefaultConfig` is the same case.

## The failure ledger (`internal/ops`)

Every multi-item operation correctly collected failures instead of aborting on
the first one — and then threw them away: the report printed the first eight
and "…and N more", and once dismissed there was no way to see the rest, let
alone act on them.

Every long flow is now an `ops.Operation`, and `ops.Result` keeps every failure
with its label and error. The operation attaches a `Retry` operation covering
exactly the failed units, and `flows.Runner` renders **Retry failed** and
**Export list** in the report. A 5000-file sync that lost twelve objects to a
flaky link costs twelve operations, not another full plan. The export exists
because a `tview.Modal` cannot scroll; `writeFailureReport`
(`internal/controller/failures.go`) writes it to the download directory. An
upload stops at its first error, so it has one failure and no retry.

Four operations cover what the controller used to open-code:

- **`ops.PairMove`** moves a list of objects, each to a place of its own: an
  undo, a batch rename, a restore from the trash. Files that share a bucket
  pair go through `TransferFiles` as one batch. Two sources with the same
  destination (two trash copies of one key) run in order instead.
- **`ops.Delete`** deletes files a thousand to a request, and folders and
  buckets one by one. `TrashKey` diverts it to the trash.
- **`ops.Undelete`** removes delete markers.
- **`ops.CrossCopy`** streams objects to another profile through a pool of
  workers, holding one transfer-queue slot. A move deletes each source object
  only after its own copy has landed, and the folder markers only when
  everything made it.

A cancel is never counted as a failure, so it offers no retry of an arbitrary
part of the work.

## Profile identity and read-only (`internal/controller/guard.go`)

The browser screen never named the open profile: the list title carried
bucket, path, selection and sort, and nothing else. With dual panes, a
cross-profile copy and a `Delete` that empties buckets, "am I in staging or
production?" was unanswerable without leaving the browser.

`identityLabel` puts profile, endpoint host, region and a read-only marker in
the frame's header — the left field of the *same row* as the version string,
since tview's `Frame` puts differently-aligned header texts on one line, so it
costs no rows. `readOnlyBlocked` is one guard called from each mutating entry
point (rather than a mode every action would have to interpret) and it names
the action it refused, because "nothing happened" is the failure mode it
replaces. The cross-profile copy checks the *destination* profile's flag: that
copy writes there and only reads here.

Below that sits a second guard, for the call somebody forgets.
`internal/model/guard.go` adds a middleware to every S3 client of a read-only
profile, and it returns `model.ErrReadOnly` before anything is signed or sent,
presigned uploads included. It works from an allow-list — `Get*`, `Head*`,
`List*` and `SelectObjectContent` — so an operation added by a later SDK is
refused until somebody decides otherwise. The TUI, the headless commands and a
cross-profile destination all build their client through
`profile.ModelConfig`, so all three get it. `guard_test.go` calls every
writing method of `Model` and fails when a new method is not classified as a
reader or a writer.

## Background transfer notices (`internal/controller/notify.go`)

Backgrounding a transfer is a promise — "carry on, I'll tell you when it's
done" — and the app kept the first half only: finishing a job wrote one
activity line and nothing else. The only way to find out was to keep opening the
transfers panel, which defeats the point.

A single long-lived ticker recomputes a header badge twice a second and queues
a redraw **only when the text changed**, so an idle app costs a string compare
and no draws. `jobs.Queue.Finish` (through `announce`) announces a job that
was backgrounded (never a foreground one, whose modal is already reporting) as
a transient notice plus the terminal bell (the bell is skipped for a job the
user cancelled themselves), through `Screen.Beep()`, captured in the view's
before-draw hook, because this tview version exposes no screen getter and a
raw write would land inside the rendered frame. A modal would have been wrong:
it would steal focus from whatever the user moved on to.

## Desktop notifications (`internal/controller/desktopnotify.go`)

The bell reaches someone watching this terminal; a backgrounded transfer is
exactly the case where they are not. The queue's announcement callback now
receives the finished `jobs.View`, so the same moment that rings the bell —
and a Glacier restore becoming readable — also posts a notification saying
which job and how it ended.

Two delivery paths, neither of which works everywhere. A **command**
(`notify-send`, `osascript`) is reliable on a desktop and useless over SSH,
where there is no display. An **escape sequence** (OSC 9, OSC 777) is turned
into a notification by the terminal itself, so it travels over SSH, but a
terminal that does not speak it may print it. `auto` therefore takes the
command only when its program is installed and (off macOS) `DISPLAY` or
`WAYLAND_DISPLAY` is set, and otherwise posts nothing; the escapes are opt-in
through `--notify` / `S3DUCK_NOTIFY`. `resolveNotifyMode` is pure, with the
platform, environment and `LookPath` injected.

Three details carry the weight:

- **Text is sanitised.** A notification names a job, and a job names object
  keys, which are arbitrary UTF-8. `cleanNotifyText` turns every C0/C1
  control into a space before the text is placed in an escape sequence or an
  argument, so a key holding `BEL` or `ESC` cannot end the OSC early and write
  raw escapes to the terminal. OSC 777's `;` field separator is replaced in
  the title; osascript gets an AppleScript string literal with its quotes and
  backslashes escaped; `notify-send` gets argv, never a shell.
- **Escapes are written between frames.** `View.WriteTerminal` writes through
  tcell's `Tty()`, from `shell.Do` — the UI goroutine, which is also where
  frames are drawn — so the sequence cannot land in the middle of one. Inside
  tmux it is wrapped in a DCS passthrough (`allow-passthrough on`, tmux 3.3+).
- **The command is detached from the terminal.** Its stdin, stdout and stderr
  are nil and it has a 5-second deadline; anything it printed would be written
  straight over the TUI. The first failure is logged once, not per job.

## Command line, go-to and `s3://` URIs (`internal/cli`, `internal/controller/location.go`)

`internal/cli` parses the arguments with its own loop rather than the `flag`
package, which stops at the first positional — `s3duck-tui s3://b --profile x`
would have dropped the profile without a word. Command-line mistakes are a
`usageError` (`errors.Is(err, cli.ErrUsage)`), whose text is the message
alone. `main` validates the launch against the loaded profiles
(`ValidateLaunch` → `resolveLaunchProfile`) *before* `Run`, so a mistyped
profile is one line on stderr with status 2, not a modal over a screen nobody
asked for. A location needs `--profile` unless exactly one profile exists:
guessing among several would browse the wrong account.

The launch location is handed to `Duck` once (`takePendingLocation`) in place
of the remembered one, and both it and go-to (`g`) end in `openLocation`. An
s3:// key is ambiguous — `logs` may be an object or the folder `logs/` — so
`openLocation` probes `HasPrefix(key + "/")` (one `ListObjectsV2` with
`MaxKeys=1`). The probe runs inside `jumpWith`, the generalisation of `jumpTo`
that decides the destination *after* the bucket is resolved and the client
re-pinned to its region; probing first would send the request to the wrong
region on AWS. A failed probe means "object": its folder is listed either way.
`locationTarget` and `resolveGoto` (absolute URI, `/` from the bucket root,
relative with `..`, cleaned with `path.Clean` — so odd keys with empty or dot
segments must be typed as a URI, which is never rewritten) are pure.

URIs are written as the AWS CLI writes them: raw keys, no percent-encoding
(`cli.FormatS3URI`), a bucket root with its slash.

## Anonymous profiles and presigned uploads

**Anonymous** (`Config.Anonymous`) switches the credential provider to
`aws.AnonymousCredentials`, the SDK's documented way to send unsigned
requests; it also stops `LoadDefaultConfig` resolving — and failing on — a
credential chain. Three things that assume credentials had to change:

- *Bucket listing.* There is no anonymous `ListBuckets`. `Model.ListBuckets`
  returns `public_buckets` instead (trimmed, de-duplicated, in order), or
  `ErrNoPublicBuckets` — whose text says what to do — and `findBucketByName`
  takes a bucket named by a location or bookmark at its word.
- *Region.* `GetBucketLocation` needs `s3:GetBucketLocation` and is refused to
  every anonymous caller, public bucket or not. `RefreshClient` uses the SDK's
  `GetBucketRegion` (a `HEAD` whose `x-amz-bucket-region` header is sent
  whatever the access decision) for an anonymous profile.
- *Links.* Unsigned, the presigner still appends `X-Amz-Expires`, which grants
  nothing and promises a deadline nothing enforces; an anonymous `Ctrl+W`
  copies the object's plain URL instead. An upload link is refused
  (`ErrAnonymousCannotSign`).

`Ctrl+V` cannot authenticate an anonymous profile, so it lists one key of each
named bucket instead (`checkPublicBuckets`). A unit test against an
`httptest` server asserts the requests carry no `Authorization` header — and
that the same call from a keyed profile does, so the test observes the switch
rather than a server that drops headers.

**Presigned upload links** (`, p`, `Model.PresignPutURL`) sign the bucket and
key only (`X-Amz-SignedHeaders=host`). The profile's SSE, checksum and
Content-Type settings are deliberately not signed: each would become a header
the uploader has to reproduce exactly, and a link that fails with
`SignatureDoesNotMatch` on a missing header is worse than one that writes
with the bucket's defaults. The flow HEADs the key and says when the link
would replace an existing object. The link is a credential, so the activity
log records that one was made — key and lifetime — never the URL. A read-only
profile refuses to make one: it is a write capability handed to someone else.

**Versioning switch** (`v` on the bucket dashboard, `SetBucketVersioning`).
`versioningChange` decides from the state the dashboard *read*: off or
suspended → enable, enabled → suspend. An unreadable state (denied,
unsupported, error) is refused rather than guessed, since suspending a bucket
whose state was merely unknown is the harmful guess; MFA delete is refused
because the call would need the root account's MFA token. The confirmation
says that enabling cannot be undone, only suspended.

## Credentials, delegated (`GetConfig`)

Static keys are fine for a long-lived MinIO key and structurally wrong for
everything temporary: an assume-role or SSO credential was stored as pasted
and simply started failing when it expired. It also left `~/.aws` profiles
that *delegate* (`sso_session`, `role_arn`, `credential_process`) unusable —
there is no key pair in them to copy.

`Config.AWSProfile` switches the credential provider to
`config.WithSharedConfigProfile`, handing the whole problem to the SDK's own
resolution chain, which knows how to run an SSO flow, assume a role, invoke a
`credential_process` and re-resolve on expiry. Nothing is stored in s3duck's
config but the profile's name. The AWS import now offers these profiles as
delegating ones instead of listing the reason they could not be imported.

What is *not* caught at open is a delegating profile that resolves to nothing.
`GetConfig` checks for `cfg.Credentials == nil` so that it could name the
profile, but with the pinned SDK (`config` v1.18.8) the check never fires: a
profile name missing from `~/.aws` is ignored rather than refused, and a
profile with no credential source falls through the chain to the EC2
instance-metadata provider, so `LoadDefaultConfig` always hands back *some*
provider. The profile opens, and the first request fails with the SDK's own
credential error — typically the opaque "no EC2 IMDS role found" the check
was written to prevent.

## Local pane (`internal/controller/localpane.go`, `internal/model/local.go`)

Upload was a modal browser that took exactly one item per flow: no
multi-select, no sorting, no size or date columns, and no view of the
destination while picking. Meanwhile the dual-pane layout, the column engine,
the selection scoping and the transfer queue all existed — for remote panes
only.

The trick that keeps this small is that a local entry is described by the same
`model.Object` as a remote one (directories carry a trailing separator in
`FullPath`, so a file and a directory of the same name cannot collide in the
selection set). Filtering, sorting, column layout and `renderList` needed **no
changes at all**; only navigation, marking, the pane title and the transfer
verbs had to learn which side they were looking at:

- the directory is part of the pane's location (`session.Location.LocalDir`),
  so a local pane survives `Tab`, and `resetPanes` builds fresh panes (it must
  not outlive a profile switch);
- `l` (`ToggleLocalPane`) opens a local pane on the *other* side, but pressed in
  the local pane it closes that one, and from single-pane mode with a hidden
  local pane it only shows it again — always acting on the other pane turned
  the remote pane local as well, leaving no bucket on screen;
- the pane's scope key gives a local pane its own selection scope — sharing the
  empty one with the buckets screen would leak marks between them;
- marking asks `canMark()` — inside a bucket, *or* in a local directory. It used
  to ask only for a bucket, which a local pane never has, so Space and Ctrl+S
  did nothing there and the multi-file upload below was impossible;
- `Ctrl+Y` from a local pane — and the palette's "Upload from the local pane",
  which now refuses unless the local pane is the active one (from a remote pane
  it read S3 keys as paths relative to the working directory) — uploads to the
  other pane's bucket+prefix
  (`LocalTargets` expands the selection, keeping each selected directory's own
  name at the destination, empty directories as folder markers), and it sends
  *exactly* that list: the overwrite scan and the transfer see the same
  targets. It used to hand the upload the directory the selection sat in,
  which the model then walked — so one marked file in `~` uploaded all of `~`,
  past a scan that had never seen those keys. A download with a local pane
  open lands in that directory rather than the profile's download directory;
- `remoteOnly` refuses the object-only actions. The local pane deliberately
  does **not** delete, rename or create: those keys have S3 meanings people
  have muscle memory for, and a mis-aimed one outside the bucket is not
  recoverable by anything this app offers. A move across the boundary is
  refused for the same reason.

## Usage browser (`internal/controller/usage.go`)

`buildSummary` answered "how big is this?" one level deep, bytes only, and
silently truncated to the top ten — so on a bucket with a hundred prefixes the
question "where did the other 4 TB go?" had no answer, and nothing said the
table was incomplete.

`buildUsageTree` folds the same recursive listing (one pass, no extra
requests) into a prefix tree whose sizes and counts accumulate up the tree, and
the browser walks it: children largest-first — size *is* the ordering here, so
folders are not floated to the top the way the file listing does it — with
share bars, object counts and a storage-class breakdown at every level. `g`
hands the location to the ordinary browser, because every action that follows
from "where are the bytes" already exists one screen over. The flat summary
now folds its overflow into one disclosed row instead of truncating.

## Preview and version diff (`internal/controller/preview.go`)

Inspecting an object's contents meant downloading it or opening `$EDITOR`,
which refuses anything binary or over 1 MiB. The missing piece was the ranged
GET: `GetObjectHead` reads a bounded window — 64 KiB, or 256 KiB when the name
says the object is compressed (see *Formatted preview*) — so previewing a
40 GiB log costs one small request, and the read is capped independently of
the range because some S3-compatible backends ignore `Range` entirely.

Binary content is rendered as a hexdump rather than refused — the question a
preview answers about a blob is usually "what *is* this?", and magic numbers
answer it. Content goes through `sanitizeText` (control bytes to dots, tabs
expanded) and `escapeForTextView`, or a log line containing `[red]` would be
swallowed as markup. The escape is `tview.Escape`, which is what this tview
understands (a tag is neutralised by an `[` before its closing `]`); it
used to double every `[` instead, which is not an escape at all —
`[default]` rendered as a lone `[` and `[red]` still coloured. It covers the
hexdump's printable-bytes gutter and the version diff as well as plain text.
The viewer is a scrollable `TextView` inside `ModalClamped`, not a `Modal`: a
Modal's text cannot scroll, and a preview that shows only what fits is not a
preview.

`unifiedDiff` is a plain LCS walk rather than Myers, and shows full context,
because a version diff is usually a config file where the surrounding lines
are the point. Identical bodies produce empty output, which is what lets the
caller say "identical" instead of opening an empty window.

The walk is quadratic in **lines**, which is why the 1 MiB cap on the bodies
bounds nothing useful on its own: a 1 MiB CSV of 40-byte rows is ~26 000 lines
a side, and the table for it is ~5 GiB of `int`. `maxDiffCells` (4 Mi cells,
~32 MiB, two 2 000-line files) is the real bound; past it the diff declines
with a message naming both line counts and suggests downloading the versions.
That covers every config file a version diff is for, and declining beats
taking the process down.

### Formatted preview (`internal/controller/previewfmt.go`)

`renderPreview` decides what the head *is* from three hints, strongest first:
the magic bytes (gzip `1f 8b`, zstd `28 b5 2f fd`, tar's `ustar` at 257), the
key's extension, and the Content-Type — which is often the generic
`application/octet-stream` and so only breaks ties. Magic beats name in both
directions: an extensionless gzip is decoded, and a `.gz` that is really text
is shown as text rather than reported undecodable.

A head is a truncated stream by construction, so every parser here is one
that degrades instead of failing at the cut:

- **Decompression** keeps what decoded before the decoder's unexpected-EOF. A
  name that says compressed gets a 256 KiB window instead of 64 KiB, because
  the unit a compressor emits is a block (zstd's run to 128 KiB) and a window
  holding no whole block decodes to nothing. Output is capped at 256 KiB.
  zstd comes from `github.com/klauspost/compress` (pinned to the last release
  that builds with the `go` line in go.mod), bounded to one goroutine and a
  64 MiB window. bzip2 and xz are not decoded: a bzip2 block can be 900 KiB,
  far past any window a preview should fetch.
- **JSON** goes through `json.Indent` when the document is complete, and
  through `reindentJSON` — a token-level re-indenter that needs no closing
  brackets — when it is not; the label says which. Sniffing an extensionless
  `{`/`[` head as JSON requires a quoted key after `{` and an object, array or
  string after `[`, because `[2024-01-01 12:00]` and `[INFO]` start log lines.
  JSON Lines are left as they are: one record per line is already the
  readable form.
- **CSV/TSV** are read with `LazyQuotes` and ragged rows allowed; the record
  that ran into the end of a truncated read is dropped (it is a fragment)
  unless the data ends on a line break. Cells are capped at 32 cells wide and
  an embedded newline is shown as `↵`, so no cell can break its row; one
  column is not a table and falls back to text.
- **tar** lists entries like `tar tv` until the first header or body the read
  did not reach, and says the listing stopped there.

Formatting hides something every time (a CSV's real quoting, a JSON file's own
layout), so whenever it changed anything the raw text of the same decoded
bytes is kept and `r` swaps between them.

### Diff against a local file (`internal/controller/difflocal.go`)

The version diff's `unifiedDiff`, aimed at the object and a local file. The
local side is looked for where the user is — the local pane's directory, by
base name, since the pane shows one directory — and otherwise where a
download would have put it (`SafeLocalPath`, so a key cannot reach outside the
download directory); when neither exists the path is asked for, prefilled
with the guess. Both bodies are capped at 1 MiB like the editor's.

`compareLocal` answers before diffing where a diff would mislead: identical
bytes are "identical"; binary bodies get a size comparison, not a hexdump
diff; and two texts that differ only in CRLF or the final newline — which
`splitLines` normalises away — are said to differ in exactly that, because a
user diffing a Windows-edited file is asking precisely that question.
`diffChangeRows` lists the first row of each run of changes, so `n` / `N` can
jump between them in a full-context diff.

## Trash (`internal/controller/trash.go`)

Undo covered move and rename; delete was the one irreversible action, and on an
unversioned bucket a mistaken folder delete had no remedy at all. With safe
delete on, `Delete` becomes a server-side move into
`<trash>/<YYYYmmdd-HHMMSS>/<original key>` — no bytes cross the wire, and the
dated folder is what keeps two deletes of the same key from colliding and what
makes a restore unambiguous (`restoreKeyFrom` inverts the mapping). Deleting
something already *inside* the trash removes it for real: otherwise the trash
could never be emptied and each attempt would nest a deeper copy of it inside
itself. Emptying the trash sizes it first and says plainly that the objects are
not recoverable.

The original key is kept *exactly*, a leading `/` included: trimming it made
`/abs/file` restore to `abs/file`, a different key. Every delete honours the
setting — the duplicate finder's `d` included, which went straight to a
permanent delete until the 2026-10-20 review — except emptying the trash, the
one delete that is never diverted. And the trash is the app's own bookkeeping,
so sync leaves it alone: its prefix is dropped from both remote sides before
planning, where a delete-extraneous sync of the bucket root used to delete
everything in it for real.

Two things follow from the trash being a move. A move is a server-side copy
that names no storage class, so a trashed object lands in STANDARD and comes
back from a restore as STANDARD, whatever class it had; and an archived
(GLACIER / DEEP_ARCHIVE) object cannot be copied until it is restored, so it
cannot be trashed either — S3 refuses the copy (`InvalidObjectState`) and the
delete reports that object as failed.

## Resumable uploads (`internal/model/mpu.go`)

A download always kept its partial file; an upload that was cut off threw away
what it had sent. From 64 MiB (`ResumeUploadMinSize`) an upload now runs its own
multipart upload instead of the SDK's uploader, and an interrupted one stays
open on the server with a record of it in the state directory.

Uploading again resumes only when everything still agrees: the same endpoint,
bucket and key, the same local path, size and modification time, the same
write options, and an upload the server still lists. Each part the server has is hashed
locally and compared before it is skipped, so a file edited in place is never
completed out of two versions. Anything else starts over, after aborting the
old upload. Below the threshold nothing changed: an unfinished upload is
aborted.

The cost is parts billed on the server for uploads nobody goes back to. Hence
the note on a cancelled transfer, the *paused* mark in `, m`, and
`DropStaleUploads`, which aborts recorded uploads older than a week when a
profile that may write is opened. It touches only uploads recorded on this
machine, never one somebody else has open.

## Access, locks and bucket rules

`internal/controller/access.go`, `locks.go` and `bucketrules.go` are the
screens; the rules themselves are in `internal/model` (`acl.go`, `lock.go`,
`bucketrules.go`) and tested there.

- An ACL alone does not say whether an object is public, so the bucket's side
  (policy, public access block, object ownership) is always read and shown with
  it. The details panel asks for an ACL only once the cursor has rested, keeps
  the answer by key and ETag, and stops asking a bucket whose endpoint has
  none.
- `ObjectLock.CheckRetention` refuses what S3 would refuse before asking, so a
  retention that cannot be undone is never sent by mistake. The governance
  bypass is sent only when the change needs it.
- Lifecycle and CORS documents are parsed strictly: an unknown field is an
  error, since a misspelt one would otherwise be dropped in silence and the
  rule saved without it. `Effects` puts a rule in words. A save re-reads the
  rules first and is refused if they are not the ones the edit started from;
  S3 has no conditional write for them, so a change in the moment between is not
  caught.

## Keymap (`internal/controller/keymap.go`)

The browser's key space was full: `Ctrl+A`–`Ctrl+Y` almost without a gap, and
`y x p u t s S r v m c e D > = / [ ]` besides. Every new feature had to
displace a binding or hide in the palette, and a user who wanted a different
layout had no way to ask.

Bindings are now data: `defaultBindings()` pairs each named action with a chord
and a description, `~/.config/s3duck-tui/keys.json` overrides any of them, and
a leader key (default `,`) opens a second namespace for what no longer fits.
`actionTable()` is the app's vocabulary, and the hotkey panel is generated from
the live keymap (`keymap.helpLines()`), so the panel can no longer drift from
what the keys do. The command palette is *not* generated: `paletteActions` is
a hand-written list of labels and calls, so a new action reaches it only when
someone adds it there. Details worth keeping:

- **The defaults are exactly what the keys did before**, pinned by a test that
  lists them, because changing one is a user-visible break.
- **A rebound action loses its default chord** — leaving both working is the
  confusing half-state.
- **An unparseable override leaves the default in place** (only a *usable*
  override counts as one), so one typo cannot silently remove a key with
  nothing to replace it. Warnings are always written to the activity log; the
  startup modal listing them appears only when `config.json` loaded cleanly,
  since a config error takes that slot (`Run`).
- **Taking a chord over is allowed, never silent.** Binding a chord another
  action holds gives it to the new action with a warning naming the loser, and
  the loser's line is dropped from the hotkey panel rather than advertising a
  key that no longer does that.
- **Ctrl+letter is matched by key constant, not by rune**: tcell reports it as
  `KeyCtrlD` with the rune cleared, so `chordKey` canonicalises both a parsed
  spec and a live event the same way. Shift is not part of the canonical form —
  it is already expressed in the rune, and terminals do not report it
  consistently for anything else.
- **The modifier rules follow from that canonical form**, and anything it
  cannot represent is refused with a warning rather than bound to something
  else. `Ctrl+` needs a letter (`Ctrl+Shift+d` is just `Ctrl+D`), and
  `Ctrl+Alt+<letter>` keeps its Alt — dropping it used to bind plain Ctrl+D,
  stealing the download key. `Shift+<letter>` means the upper-case letter
  (`Shift+s` is `S`); `Shift+` on a character with no upper case is refused —
  write the shifted character itself. Only `Alt+` combines with a named key
  (`Alt+Left`): `Ctrl+Down` used to bind plain Down, taking the cursor key
  away.
- **An unknown key after the leader does nothing** rather than falling
  through: `,` then a typo must not delete anything.

## Persistent activity log and session restore (`internal/controller/audit.go`)

The activity log was a 200-entry ring that died with the process. For a tool
that empties buckets, moves objects between accounts and deletes versions
permanently, "what did I do yesterday?" is a reasonable question with nowhere
to look.

`logActivity` now also appends `timestamp<TAB>profile<TAB>message` to
`$XDG_STATE_HOME/s3duck-tui/activity.log` (mode 0600, rotated once at 2 MiB —
two files is enough to answer "what happened recently", and unbounded rotation
is a disk-space surprise). Message newlines and tabs are folded to spaces, so
a key or an error text cannot forge an entry or shift the columns. Write errors
are deliberately dropped: an unwritable log must never interrupt the operation
it is describing.

The same file's neighbour question — "where was I?" — is answered by
`LastBucket`/`LastPrefix` on the profile, recorded in memory
(`rememberLocation`) and written out when the profile is closed (Ctrl+P) or
the app quits through Ctrl+Q — one config rewrite per navigation would mean
rewriting a file full of credentials dozens of times a minute. A local pane
records nothing (it has no bucket; its profile keeps the previous location);
in dual mode the remote pane opposite is still recorded, and Ctrl+C, which tview handles by stopping the application
directly, bypasses the save altogether.

The write itself is `config.Params.SaveLocation(name, bucket, prefix)`, and it
is careful in a way an explicit save does not need to be, because the user
never asked for it. It writes nothing when the config failed to load: the
automatic save used to go through `WriteConfig`, which on startup moved the
unreadable file aside, replaced it with an empty list and cleared the error
before the "Config error" modal could show it, so one typo in `config.json`
silently cost every profile. It re-reads the file and patches only that
profile's `last_bucket`/`last_prefix`, so quitting one instance no longer
erases profiles or bookmarks another instance saved since this one started —
and patches them into the file's own JSON (a `[]map[string]json.RawMessage`),
not through `Config`, whose round trip dropped every field this build does not
know from every profile.
And it writes nothing when the location has not changed.

`restoreLocation` must run on the UI goroutine, because `jumpTo` clears the
filter box and the details pane synchronously before spawning its own
goroutine. A remembered bucket that has since gone leaves the user on the
bucket list: the failed jump still lists the pane, which used to be left
showing the profile rows — where Enter opened a profile.

## Query syntax (`internal/match`, wrapped by `internal/controller/match.go`)

The filter and the search were case-insensitive substring tests. One matcher
now serves the in-listing filter, the recursive search and sync's exclude list,
with the mode picked from the query itself so there is no toggle to discover:
plain text is a substring, anything containing `*` or `?` is an anchored glob,
and an `re:` prefix is a regular expression (case-insensitive unless the
pattern says otherwise).

Two decisions worth recording. The glob dialect is two metacharacters wide and
`*` **crosses `/`**, unlike `path.Match`: the recursive search matches full
keys, and `*.log` there has to find `logs/2024/app.log` or the feature is
useless. And `globMatch` is an iterative two-cursor scan with one backtrack
point rather than recursion — a pattern like `*a*b*c` over a long key would
otherwise branch exponentially, and keys here arrive from listings that can
hold a hundred thousand of them. (A `*` in the pattern is tried as the wildcard
before it is tried as a character, or a key holding a literal `*` at that
position consumed the wildcard and failed to match.)

Conditions on size, age, date, class and type (`match.Query`,
`internal/match/query.go`) sit beside the name pattern. A query without one is
read exactly as before, spaces included. Something a listing does not know
does not match, which is why a size condition hides folders.

A pattern (`re:`) or a condition can be unreadable, and each consumer treats that according to what
an empty answer would mean. The live filter degrades to *matching nothing*, and
the pane title marks it `(bad pattern)` — the mode, not the compiler's reason:
silently ignoring the query would look like the filter had been applied and
found everything. The recursive search refuses to start and shows the error,
since an empty result would read as "no matches". And a sync exclude that does
not compile stops the run, because an exclude matching nothing puts the path it
was meant to protect into the delete plan.

## Download as one archive (`internal/ops/archive.go`)

`ops.Archive` streams the resolved objects — the same expansion a download
uses, `resolveTargets` — into one `.tar.gz` or `.zip`, through the `Opener`
port (`model.OpenObject`: a GET whose body is read through the profile's
bandwidth cap). Nothing is staged on disk, so archiving a folder needs only
the archive's own space. It runs through the shared `Runner` like any
transfer: confirmation, gate, background, cancel, failure list.

An archive is one stream, so objects go in one at a time and there is no
worker pool. Failures split by *when* they happen. An object that cannot be
opened (denied, an archived Glacier object, deleted since the listing) has
nothing written yet, so it is left out and reported and the archive stays
whole. One that fails mid-body cannot be left out — its entry header already
declared the full size — so the run is abandoned rather than leave a file that
looks finished and is not. The archive is built in a hidden temp file beside
the destination, synced and renamed into place only when every entry is in; a
cancelled or abandoned run leaves nothing, and an existing archive of that
name (replaced only after the overwrite question) survives until then. Done is
counted only after the rename, and a run where nothing could be opened writes
no file at all.

Entry names are relative to the browsed prefix (`ArchiveEntryName`): empty
segments collapse, and a `..` segment is refused — the zip-slip a download
refuses, moved to where an extracting tool would meet it. Two keys that land
on one name (`a//b`, `a/b`) are refused rather than both written, since
extraction would keep only the last. A zip stores already-compressed formats
(images, video, archives, Parquet) instead of deflating them again and
declares each entry's size up front, so the writer can choose zip64 for one
over 4 GiB before it starts. Times are truncated to whole seconds: tar would
otherwise switch to PAX headers for nothing, and zip's DOS time cannot hold
them anyway.

## Transfer width (`transfer_workers`)

`ops.Upload`, `ops.Download`, `ops.Sync` and `ops.CrossCopy` each run a bounded
pool; `transfer_workers` sets its width per profile (1–16). The default is
`ops.TransferWidth`: 4, or 8 when the objects average 1 MiB or less, because
those wait for answers rather than for bytes. A bucket-to-bucket sync and the
command line's server-side copies take 8 too: the server moves the bytes. An
upload's pool is inside `Model.UploadTargets`, whose first failure stops the
rest. It used to send a folder one file at a time whatever the setting.
It widens one job, not the queue — the `jobs.Queue` gate still lets two jobs
move bytes at once — and `max_bytes_per_sec` still caps everything together.
The cap of 16 is where a single client stops gaining throughput and starts
collecting SlowDown answers, and each download worker holds a 5 MiB buffer.
The form shows the default as a blank rather than a 4, so a number on it is
always a choice someone made.

## Mark by pattern (`internal/controller/marks.go`)

Midnight Commander's `+` / `-` / `*`. The pattern is the filter's own query
(`match.go`), matched against the displayed name, and the scope is what the
filter lets through — the same scope as Ctrl+S, so a mark never lands on a row
the user cannot see. Folders are left out unless *Include folders* is ticked:
a folder mark is a recursive one, and `*` then Delete should not take a tree
with it. The last pattern and checkbox are offered again.

## Glacier restore tracker (`internal/controller/restores.go`)

A restore is asynchronous — minutes for Expedited, hours for Standard, up to
two days for Bulk — and the app used to say only "check the status with m or
c". The tracker remembers every restore requested with `c`, and any already
in progress that `c` sees, in `restores.json` beside the activity log (state,
not configuration; the wait outlives a session).

`nextRestoreState` is the whole judgement, a pure function of the previous
state and one HEAD: `ongoing-request="true"` is pending; `false` is ready
(with its expiry) and, if the previous state was not ready, the moment worth
the bell; no restore header on an archived object is *expired* after ready and
*not restoring* otherwise; a non-archive class is *not archived*; 404 is
*gone*; any other failure is *check failed*, kept and retried. Expired, not
restoring, not archived and gone are final and never checked again.

`runRestorePoller` ticks every minute for the app's lifetime, but the tick
only schedules a round on the UI goroutine, where the open profile and its
client are read without a race; the HEADs run off it, at most 100 per round,
serialised by `restoreCheckMu` against a manual `r`. Ready restores are
re-checked every 30 minutes, only to notice their expiry. Opening a profile
checks at once. A ready transition logs, sets the header notice and rings the
bell; the class column shows `restoring` / `restored` for tracked objects
(`restoreCell`) in place of the class.

## Profile export (`internal/controller/export.go`)

`x` on the profiles screen renders the highlighted profile for the AWS CLI
(`~/.aws/config` + `credentials`, with `endpoint_url` and path-style
addressing for a custom endpoint, since that is how this app addresses one),
`mc alias set`, or an rclone remote. The secret key and session token are
never written — placeholders stand in — so the snippet is safe to paste into a
ticket; the access key ID is kept as the identifier of which secret to fill
in. A delegating profile exports its delegation instead (the endpoint lines
for its own `~/.aws` profile; rclone's `env_auth` + `profile`), and mc, which
cannot read `~/.aws`, says so. `exportProfile` is pure and tested; the viewer
copies (`c`) or writes the snippet to a 0600 file in the profile's download
directory (`w`), the latter for the SSH sessions where no clipboard exists.

## Known limitations

| Area | Description |
|---|---|
| ~~Navigation race~~ | **Fixed.** The live fields it described (`c.currentBucket`, `c.restoreNext`) no longer exist: a pane is now a `session.Pane` with one mutex over its whole location, and `Down()`/`jumpTo`/`navigateTo` capture the `*session.Pane` on the UI goroutine before spawning. A Tab during a slow bucket-open therefore cannot redirect a navigation into the other pane, and `Pane.Enter` writes bucket, prefix and cursor target under one lock so no reader sees the new bucket paired with the old prefix. Listings, copy/move, cut-paste and rename capture their pane the same way (see *Dual-pane*). |
| ~~No retries on upload~~ | **Fixed.** Every upload path (`UploadFile`, and through it `UploadTargets` and sync; `CrossCopy`) shares `newUploader`, which installs the SDK's standard retryer (`uploadMaxAttempts` = 3) and sizes parts to fit S3's 10 000-part limit. Retries are safe because the uploader buffers each part of a non-seekable body before sending it, so a retry resends the buffered part rather than re-reading a consumed stream. An upload still stops at its first failed file, with no Retry button; a large one goes on from where it stopped when started again. |
| **Sequential per-file overwrite** | Overwrite decisions block Phase 1 completion. For a large selection with many conflicts the user answers before any download starts — one dialog per conflict unless *Overwrite All* or *Skip All* settles the rest at once. |
| **Remote→remote sync progress is per object** | The transfer happens inside S3, so the client sees only completed operations: the byte gauge advances by each object's size when its copy is acknowledged, with nothing in between — a single 50 GiB object reads 0% until it is done. |
| **Cross-bucket copy/move is same-endpoint only** | `CopyKeys` / `MoveKeys` take separate source/destination buckets and issue a server-side copy, so both buckets must be reachable through the one configured endpoint. This covers any single S3-compatible endpoint (MinIO/Ceph) and same-region AWS. Copying between AWS buckets in *different regions* is not handled (the client stays pinned to the source region); across *profiles*, `>` streams through the client instead. |
| **Copies land in STANDARD; archived objects cannot move** | A server-side copy that names no class is written as STANDARD — so a `STANDARD_IA` or `INTELLIGENT_TIERING` object is STANDARD after a move or a rename, and comes back from a trash-and-restore as STANDARD. GLACIER / DEEP_ARCHIVE objects cannot be copied, moved, renamed or trashed until restored: S3 answers `InvalidObjectState`. Only the in-place rewrites (storage-class change, metadata save, version restore) name a class, to keep or set it. |
| ~~`CreateBucket` uses the last bucket's region~~ | **Fixed.** Clients are kept per region (`internal/model/clients.go`), so entering a bucket no longer changes the profile's; a new bucket is created there unless the form names another. |
| ~~Copies fail above 5 GiB~~ | **Fixed.** Sources over `MultipartCopyThreshold` are copied part by part with `UploadPartCopy` (see *Large copies*). |
| **Multipart copies carry no additional checksum** | `UploadPartCopy` cannot send part checksums, so a copy over 5 GiB is created without `checksum_algo` (declaring it made every such copy fail). The copy is reported as not verifiable afterwards. |
| **Resume is for large transfers only** | (Uploads from 64 MiB: see *Resumable uploads*. For downloads, across runs. Within one, any `OpenObject` stream resumes a broken body in place; see *Resume*.) Objects of 8 MiB or more keep a partial (`.name.<hash>.s3duck-part` + `.s3duck-resume`) when cancelled, failed or quit, and resume from it; smaller ones restart, their temp file removed. A partial nobody resumes stays (hidden) until the same object is downloaded to the same place again. Two instances downloading one object to one place at once would share a partial; nothing locks it. Archives (`, z`) do not resume. |
| ~~Sync compares size + mtime, not content~~ | **Fixed (optional).** The sync form's *Compare content by checksum* fills `SyncEntry.Sum` from the object's stored whole-object checksum (or its plain-MD5 ETag) and a locally computed one, and `syncer.Plan` compares those when both sides agree on the algorithm. It costs one request per remote object and a full read per local one, so it is a choice rather than the default; paths where either side cannot produce a comparable sum fall back to size+mtime. |
| **An upload sync straight after a download sync re-uploads** | A downloaded file's local mtime is its download time, which is newer than the object's `LastModified`. Reversing the direction therefore sees "source is newer" for every file and re-sends them once (sizes are equal, so nothing is corrupted, and the second reversal is a no-op). This matches `aws s3 sync` semantics; the dry-run plan shows it before anything moves — and *Compare content by checksum* avoids it entirely. |
| ~~Sync applies one operation at a time~~ | **Fixed.** `ops.Sync` uses a worker pool (4 wide, or the profile's `transfer_workers`) with a writes-then-deletes barrier (see *Sync* above). |
| ~~Sync direction is one-way~~ | **Fixed.** *local ⇄ remote* merges both ways against a recorded base, with a conflict policy (see *Two-way sync*). remote ⇄ remote stays one-way. |
| **Download sync and unusual keys** | A non-canonical key such as `a//b.txt` is planned as a create of `a//b.txt` *and* a delete of the local `a/b.txt` — the same file — so delete-extraneous removes what the run just downloaded. (Symlinked local subdirectories are no longer written through: sync leaves them out on both sides, see *Sync*.) |
| **Static session tokens expire, silently** | A *stored* temporary credential is used as-is: when it expires, calls start failing with an auth error and s3duck neither refreshes it nor warns beforehand. The fix is not to store one — set the profile's `aws_profile` instead and the SDK re-resolves (and re-runs SSO / assume-role) on expiry. |
| **An ordinary delete on a versioned bucket frees nothing** | `Delete` (and a move's delete half) writes delete markers, as S3 defines it, so the history and its storage stay; the deleted keys are reachable with `, D`. To free the space, purge (`, X`). Deleting a bucket purges it. |
| **The deleted-objects view is capped** | `, D` scans the whole subtree's versions and stops at 5 000 deleted keys; a deeper folder narrows it. |
| **Bulk metadata edits rewrite each object** | A metadata change is a server-side copy per object (a new version on a versioned bucket, and the multipart path for anything over 5 GiB); a tags-only edit is not. |
| **Whitespace keys** | Every secondary-text reader trims the key, so `"dir/report "` resolves to `"dir/report"` in lookups (wrong object if both exist, silent no-op if only the padded one does). |
| **Versioning needs a versioned bucket** | On an unversioned bucket S3 reports a single `null` version; the browser shows exactly that rather than hiding the feature. Turn versioning on from the bucket dashboard (`, b`, then `v`). |
| **Anonymous profiles see only what they are told** | There is no anonymous bucket listing, so the bucket screen shows `public_buckets` and nothing else; any other public bucket is reached with `g`. Writes are not refused up front — S3 answers AccessDenied, except on the rare public-write bucket. |
| **Notifications are best-effort** | `auto` posts nothing over SSH (no display); the OSC modes depend on the terminal, and inside tmux on `allow-passthrough`. A terminal that does not understand OSC 9 / 777 may show nothing or, rarely, stray characters — which is why they are opt-in. |
| **A presigned upload link writes with the bucket's defaults** | The profile's SSE, checksum and Content-Type are not part of the link (see *Anonymous profiles and presigned uploads*), and the uploader's own `Content-Type` header, if any, is what the object gets. |
| **Restores are checked only while their profile is open** | The tracker polls the open profile's restores (a HEAD per object per minute); another profile's wait out until it is opened, which then checks at once. The HEAD goes through the open client, which is pinned to the region of the last bucket entered, so on AWS a restore in a bucket of another region reads *check failed* until a bucket in that region is entered. |
| **Archives are written one object at a time** | A tar or zip is a single stream, so `, z` cannot parallelise the way a download does, and an object that fails mid-transfer abandons the whole archive (one that cannot be opened is only left out). |
| **The preview decodes gzip and zstd only** | bzip2 and xz heads are shown as a hexdump: a bzip2 block can be 900 KiB, past any window a preview should read. A zip cannot be listed from its head at all — its directory is at the end. |
| **Profile export leaves the secrets to fill in** | By design: the secret key and any session token are placeholders. mc takes no session token on `alias set` and cannot read `~/.aws`, which the export says rather than working around. |
| **Metadata edits rewrite the object** | A metadata save is a server-side copy onto the same key. On a versioned bucket that creates a new version; the ETag may also change for multipart objects (and always does when the object is large enough to take the multipart-copy path, which re-chunks it). |
| **Undo and sync do not prompt before overwriting** | Copy, move, rename, paste, upload and trash restore confirm first (see *Overwrite confirmation*). Sync is exempt because its dry-run plan already lists the updates; undo because it has its own confirmation and restores objects to where they just were — leaving alone whatever the original move skipped. An undo belongs to the profile its move ran in; anywhere else `u` says "Nothing to undo in this profile". In-place rewrites (metadata, storage class, version restore, editor save) do not prompt either. |
| **The inactive pane keeps its previous column layout** | `renderList` renders the active pane, so right after `Ctrl+O` the other pane still shows columns sized for the previous width. It self-heals the moment you `Tab` to it (`swapAndFocus` re-fetches and re-renders). Fixing it properly needs a render path that can target a pane other than the active one. |
| ~~Summary top-10 cap~~ | **Fixed.** The graph folds everything past the top ten into one disclosed row, and the usage browser (`G`) walks the whole tree without a cap. |
| ~~Cancellation doesn't reach listing phases~~ | **Mostly fixed.** Context is plumbed through `List`/`ListObjects`/`ListBuckets`/`Delete`/`EmptyBucket`/`ListRemoteEntries`/`ResolveDownloadObjects`/`PlannedCopyKeys`, and every scan (delete sizing, download resolution, summary, usage, duplicates, search, sync, compare) runs behind a cancellable wait modal. The exception is the overwrite pre-scan: its `PlannedCopyKeys` listing runs on `context.Background()` behind an uncancellable wait (see *Streamed, cancellable listings*). |
| **Listings cap at 20 000 objects per level** | A prefix with more keys at one level is listed to `listCap` and marked *partial* in the title; the rest is reachable through the recursive search (Ctrl+F) or the usage browser. The cap exists because a `tview.List` holding a hundred thousand rows is slower to render than the listing was to fetch. |
| **The local pane never deletes, renames or creates locally** | It browses, marks and uploads, and a download with it open lands in its directory; it does not delete, rename or create. Deliberate: those keys have S3 meanings, and a mis-aimed one outside the bucket is beyond anything this app can undo. A move across the pane boundary is refused for the same reason. |
| **Local-pane navigation gaps** | A history entry is a bucket and a prefix, so back/forward does nothing in a local pane — replaying a remote entry there used to attach a bucket while the directory stayed, a hybrid whose Ctrl+U uploaded into a bucket shown nowhere. And opening the local pane (`l`) from single-pane mode after dual mode was used before reopens pane 1 at its old location rather than at the current one (a pane 1 that was already local is simply shown again). |
| **A trashed object still costs storage** | Safe delete is a move, not a removal: the objects stay in the bucket — in STANDARD, whatever class they had, since the move is a copy that names none — until the trash is emptied. On a versioned bucket the move also leaves a delete marker at the original key. |
| **Verification cannot cover every object** | A multipart object is verified by repeating its part split; where the split cannot be found out, and for an SSE-KMS object without an additional checksum, only the size can be compared, and `VerifyLocalFile` says so rather than comparing a hash that could never match. |
| **Object ACLs are canned** | The access dialog shows every grant but writes only `private` and `public-read`. There is no bulk read of ACLs in S3, so *Find public objects* costs a request per object. MinIO does not implement object ACLs, so the test suites cover the dialog and the bucket policy, not a really public ACL. |
| **Paused uploads cost storage** | An interrupted upload of 64 MiB or more keeps its parts on the server until it is resumed, aborted (`, m`) or a week old when its profile is next opened. Nothing removes it if the profile is never opened again; a lifecycle rule (the dashboard's template *Abort incomplete multipart uploads after 7 days*) does. |
| **Download verification runs after the rename** | The file is checked at its target name, so on a mismatch with Overwrite chosen the previous file has already been replaced and the corrupt one stays in its place — reported as a failure, but not rolled back. |
| **`GetObjectAttributes` support varies** | S3-compatible backends may not implement it; `ObjectChecksum` then falls back to the HEAD ETag, which limits verification to single-part objects. Reported, not silently degraded. |
| **The keymap covers the browser only** | `keys.json` rebinds the browser's actions; the profiles screen and the modal overlays keep their built-in keys. Rebinding a chord the modals also use (Esc, Enter) affects only the browser. |
| **The activity log is append-only and unencrypted** | It records profile and bucket names, the object name for single-object actions and each downloaded key, and counts for bulk ones (a folder delete or copy, a sync) — never credentials — at mode 0600, rotated once at 2 MiB. Delete the file to clear it; there is no in-app purge. |
| **Ctrl+C does not save the location** | tview handles Ctrl+C by stopping the application directly, past `Stop`, so the last location is not written; quit with Ctrl+Q to keep it. |
| **Headless commands are one profile** | `cp` between buckets is a server-side copy, so it stays inside one profile (`>` in the TUI streams across profiles). Recursive copies run `transfer_workers` objects at a time, as `sync` does. A hard-killed download leaves its hidden temp file. |
| **The full-resolution image view guesses the cell size** | Where the terminal reports no pixel size, Sixel output assumes 10×20-pixel cells and may come out smaller or larger than the screen; Kitty and iTerm2 scale by cells and are unaffected. Detection cannot see through tmux or screen. An animated GIF shows its first frame. |
| **Truecolor themes on 256-colour terminals** | `, T` switches theme live, but a terminal without truecolor approximates the RGB palettes with its nearest colours. |
| **The version diff is bounded by line count** | `unifiedDiff`'s LCS table is quadratic in lines, so `maxDiffCells` (4 Mi cells, two ~2 000-line files) bounds it rather than the 1 MiB body cap, which would permit a multi-gigabyte table. A larger pair is declined with both line counts named; download the two versions and diff them locally. |

---

## Export a listing (`internal/controller/listingexport.go`)

`exportRow` is the one row type for the browser (`exportRowFor`), the search
hits (`searchExportRows`) and a usage level (`usageExportRows`), so a column
means the same in each file. `encodeRows` writes CSV through `encoding/csv` —
a key holding commas, quotes or newlines stays one record — with RFC 3339 UTC
times, or indented JSON with HTML escaping off. CSV cells starting with `=`,
`+`, `-`, `@`, tab or CR get a leading `'`: a key is attacker-controlled on a
shared bucket, and spreadsheets run such cells as formulas. JSON is verbatim.
The file goes to the download directory through a temp file renamed into
place, named after what was exported and when (`listingFileName`).

## Fixed in the 0.14.0 round

Found while building and end-to-end testing it:

- **The summary's focused button was inherited from the progress modal.**
  After pressing Cancel (the second button), Enter on the summary pressed its
  second button, *Copy report*, instead of *Done*. The summary now focuses
  Done (`TestSummaryFocusesDone`).
- **A cancel after the last range was written kept the download as a
  partial** (see *Resume* above).

## Fixed in the 0.12.0 deep review

Five independent reviews (the 0.12.0 diff, the S3 layer, the operation
layer, the controller flows, and config/security). Each fix below has a test
that fails without it.

- **A large copy planned from a stale size truncated the object.** The
  multipart path planned its byte ranges from the size its caller passed — a
  folder listing, a sync plan, or the metadata editor's HEAD, any of which can
  be hours old — and threw away the size its own fresh HEAD reported. An object
  rewritten larger since it was listed was copied as its old length and the
  copy reported success; a move then deleted the whole source, and a metadata
  save truncated a >5 GiB object in place. `runCopy` now always HEADs on the
  multipart path and plans from that size (falling back to a single request if
  the object shrank below the threshold), and every `UploadPartCopy` is
  conditional on that ETag (`CopySourceIfMatch`), so a source replaced while
  its parts are in flight fails instead of assembling two versions. Unit
  tests against a fake S3 and an integration test against MinIO.
- **A cancelled upload left its parts on the server.** The SDK's own cleanup
  aborts a failed multipart upload on the upload's context — the one a cancel
  has just killed — so the abort never left the client and the parts stayed,
  billed. Uploads now leave cleanup to `uploadObject`, which aborts on a
  detached context with its own deadline (the rule the copy path already
  followed).
- **Quitting abandoned running transfers.** Ctrl+Q stopped the process under
  them: no worker's cleanup ran, so downloads left `.s3duck-part` files and
  uploads left open multipart uploads, with nothing logged. With transfers
  active, quitting now asks, then cancels them all and waits (up to 15 s) for
  each to clean up; an e2e scenario checks the download directory and
  `ListMultipartUploads` after the exit. (Ctrl+C still bypasses `Stop`.)
- **A short download was reported as a success.** The ranged downloader does
  not check that each range arrived whole, so a short 206, or an object
  replaced by a shorter one mid-transfer, renamed a truncated file over the
  target. A byte count other than the listed size is now refused
  (`ErrSizeMismatch`) and the temp file discarded.
- **Two preview memory bombs.** A CSV whose one very wide row widened every
  other row (62 KB → 1.6 GB rendered), and deeply nested JSON indented before
  its size was checked (506 bytes gzipped → 5.8 GB). Past 64 columns a head is
  not laid out as a table, the table stops at 1 MiB of output, and
  `indentedSizeAtMost` bounds the indent in one scan before `json.Indent`
  runs. Both old versions run out of memory under the tests.
- **Colour tags in object names.** Error and success toasts, confirmations
  (undo, the download overwrite question, presign expiry, profile copy and
  delete, empty trash), the operation summary and every progress text, wait
  modals, search and bookmark rows, the verify result, the activity log view, the usage
  browser, diff headers, the header's status notice and the storage-class
  column all passed keys and server text to tag-parsing widgets, so
  `logs/[draft]/x.txt` was shown — and, in the clipboard fallbacks, copied by
  hand — as `logs//x.txt`. A diff header with a newline in its key also forged
  a diff line. All are escaped now.
- **A render could land in the pane just tabbed to.** `renderList`
  snapshotted the active pane off the UI goroutine and drew into whatever pane
  was active when its closure ran, so a Tab in between put pane A's rows and
  title into pane B's list — where Delete, resolving the highlighted name
  against B, removed a same-named object from B's bucket while the screen
  named A's. The render now belongs to the pane it read and is dropped if that
  pane lost focus (it is re-fetched when focus returns).
- **The duplicate finder counted trashed copies** as copies that remain, so
  the live object could be deleted as redundant and the next Empty Trash lost
  the content. The trash is left out of the scan, as sync leaves it out.
- **The end-of-run summary took focus from a dialog above it**, so an Enter
  meant for an overwrite question pressed the hidden summary's Done. It now
  takes focus only from the top of the stack (`Shell.IsTop`).
- **A launch location leaked into the next profile.** When the profile named
  on the command line failed to open, its `s3://` location stayed pending and
  was applied to whichever profile was opened next — another account.
- **The config temp file** was a fixed `config.json.tmp`: written through an
  existing file's mode, and through a symlink, so a planted one in a shared
  `--config` directory received every secret key (and `config.json` became the
  link). It is now `os.CreateTemp` (0600), fsynced before the rename.
- **Smaller ones:** a server-supplied version ID could put a version download
  one directory up (`report./../../x.txt`); archive entry names kept `\` and a
  drive prefix, a zip-slip on Windows extractors; a download that landed just
  as Cancel was pressed was not counted; relative go-to rewrote the current
  folder's own empty segments; Ctrl+V checked public buckets without pinning
  their region; notify-send bodies were not markup-escaped; an upload link
  signed with temporary credentials did not say it dies with them; the
  editor's lost-update guard let a copy read without an ETag through; and the
  dashboard reopened after the user had closed it.

Found and left open: a folder delete that
cannot run on a safe-delete profile whose trash prefix is inside the folder,
the delete confirmation not saying a delete inside the trash is permanent,
tags dropped by a large copy when they cannot be read, upload memory for very large files, an
archive's file/folder name collision, skipped counts in summaries, and
case-insensitive download sync.

## Fixed in the 0.12.0 round

Both found by the new end-to-end scenarios, both older than the round:

- **A launch into a location lost its cursor target.** `renderList` took the
  pane's one-shot restore target on every render. The resize hook renders on
  the first frame, and when a profile is opened straight into a location (the
  new launch argument) that frame comes before the listing: the render spent
  the target on an empty snapshot, and the real listing then put the cursor on
  `..`. An empty snapshot now leaves the target pending — a navigation drops
  the old rows, so empty means the listing has not landed. The same gap could
  swallow any jump's target whose listing raced a resize.
- **The header swallowed bracketed text.** The identity line went through
  `Frame.AddText`, which parses colour tags, so `[ANONYMOUS]` vanished and a
  profile named `[red]prod` would have been drawn as `prod` in red;
  `[READ-ONLY]` only survived because `-` is not a tag character. It is
  escaped now (`TestIdentityIsNotParsedAsTags`).

- **`quit()` failed one run in three, on any binary.** tmux marks a pane dead
  when its pty closes, before it reaps the process — and with a process that
  exits as fast as this one, tmux 3.4 sometimes never reaps it at all, leaving
  a zombie and a `#{pane_dead_status}` that stays empty. The harness read that
  as "exited with status ''" or, waiting longer, "did not exit". A dead pane
  with no status is now asked again, and a zombie's status is read from
  `/proc/<pid>/stat` (its last field is the wait status the kernel keeps for
  an unreaped child); 30 runs out of 30 pass where 8 of 25 failed on the
  pre-round binary.

And one in the round's own code before it shipped: `cli` wrapped its usage
errors with `%w` and `main` unwrapped them to drop the prefix, which printed
the bare sentinel — "usage" — instead of what was wrong (`TestRunRejectsBadArguments`).

## Fixed in the 2026-10-22 corner-case round

Found by driving the new features against a live endpoint with awkward input,
which is the only way this class shows up: every unit test feeds these
functions names that contain no brackets.

**Colour tags in text the app did not write.** tview renders `[red]` as
markup wherever dynamic colours are on, which is every list row, every modal
and **every widget title**. `listRow` and `deleteConfirmText` had always
escaped their keys; nothing else did. So an object named `logs/[red]alert.log`
was shown as `logs/alert.log` in the details panel, in the preview's title bar,
in the properties modal and in the metadata, storage-class and version
dialogs — the one piece of chrome that says *which* object you are acting on
named a different one. A profile named `[red]prod` did the same on the
profiles screen, and a bucket or prefix containing a bracket pair recoloured
the browser's own title.

The rule is now applied wherever untrusted text reaches a rendered string:
object keys, bucket names, prefixes, profile names, local paths and the search
query are escaped at the point of formatting (`tview.Escape`). Two details
worth keeping in mind when adding to this:

- A title mixes markup the app *does* mean (`[yellow]listing… 400`) with data
  it does not, so the escape goes around the data, never the whole string.
- `fillConfigData` escapes a row's **primary** text and leaves its secondary
  text raw: the secondary is that row's lookup key (`ConfigEntryByName`) and is
  never drawn, so escaping it would break the lookup instead of the display.

`filePropertiesText` was split out of `ShowFileProperties` for the same reason
`deleteConfirmText` exists: the escaping is then a pure function with a test,
rather than a line inside a widget call that no test can see.

## Fixed in the 2026-10-21 review

Five parallel read-throughs of the refactored tree (model, ops/jobs/session,
controller, the feature files, and config/build/docs), every finding checked
against the code before it was fixed. The first group could delete, overwrite
or upload the wrong thing; the second locked the UI or ran an action against
the wrong account; the rest are smaller. The version stays 0.10.2.

- **A pane kept the previous bucket's rows after moving to another bucket.**
  `session.Pane`'s setters changed the location but kept the object map, which
  is what every action resolves a row against — while the bucket it acts in
  comes from the location. Until the new listing landed, and for good when it
  failed (AccessDenied, a timeout: the error toast closed and the screen looked
  exactly like bucket A), Delete on folder `logs/` removed bucket B's `logs/`,
  a move copied and deleted B's same-named keys, and a Space marked phantom
  keys. Every change of location now drops the map (`relocateLocked`), the
  listing reads the location once and stores its result only if the pane is
  still there (`Pane.SetListing`, which also keeps a cancelled stale listing
  out), and a failed listing re-renders the pane where it really is.
- **A sync rooted inside the trash saw that side as empty.** `dropTrash`
  filtered every entry once the side's prefix was itself under the trash, so
  syncing a trash stamp folder anywhere read "already in sync" — and with
  delete-extraneous planned deleting everything at the destination. A
  destination inside the trash planned every file as a create. A side rooted
  in the trash is now left as it is, and the trash is filtered from the local
  side of a local↔remote run as well as the remote one.
- **Symlinks below a synced or uploaded root vanished.** `filepath.Walk` lstats
  every entry, so a symlinked file or directory was skipped as "not regular":
  a delete-extraneous upload sync then planned deleting every remote copy of a
  symlinked directory's files, and a plain upload left them out while
  reporting "Done: N of N". Links to regular files are now followed (with the
  target's size and mtime: `followFileLink`), and `WalkLocalTree` reports
  links to directories and dangling links as opaque, so sync leaves both sides'
  entries under them out of the comparison (`dropUnder`). Directory links are
  not followed: one can loop, or lead anywhere on the filesystem.
- **A folder named `/` was read as the bucket root.** `NormalizePrefix` mapped
  `/` to `""`, but keys that begin with a slash list under a real folder whose
  path is exactly `/`. Inside it, an upload wrote root keys (and its overwrite
  prompt named root objects as if they were the folder's), and a sync — or its
  delete-extraneous plan — covered the whole bucket. The "bare `/` is the root"
  rule now applies only to typed destination prefixes (`NormalizeTypedPrefix`).
- **"Upload from the local pane" uploaded files from the working directory.**
  The palette offers it from any pane, and from a remote one it read the
  highlighted S3 keys as local paths: `Documents/` in a bucket uploaded
  `./Documents` — usually `~/Documents` — with no confirmation unless something
  conflicted. It now requires the local pane to be the active one.
- **A truncated listing page without a continuation token ended the listing
  silently.** The SDK's paginator simply stops there, so a backend that omits
  the token handed back a partial listing with a nil error — the shape a
  delete-extraneous download sync, `EmptyBucket` and a delete-size scan all
  take as the whole truth. The recursive listing now fails with
  `model.ErrTruncatedListing`; the browser keeps the pages that arrived and
  marks the pane partial.
- **Ctrl+P from the right pane locked the keyboard.** `resetPanes` collapsed
  the layout but left focus on the right pane's list, no longer on screen;
  tview then delivered no key to anything, overlays included, and only Ctrl+Q
  (which ends any background transfers) still worked. The same happened from
  the palette's "Back to profiles".
- **Copy/move and sync could run in the wrong profile.** Both dialogs appear
  after a bucket-list round trip, and both read `c.model` when the dialog
  appeared and again when its button was pressed. A profile switch in between
  ran the move through the new profile's client with the old profile's bucket
  and key names — copying, and deleting, in a same-named bucket there, past its
  read-only flag. The client is captured up front and a stale form is dropped.
- **`l` pressed in the local pane turned the remote pane local as well.** It
  always acted on the *other* pane, so the footer's "Close local" made both
  panes local and lost the remote location. It now closes the pane it is
  pressed in, and only reshows a hidden local pane. Back/forward is a no-op in
  a local pane (replaying a remote history entry built a hybrid that sent
  Ctrl+U uploads into an unseen bucket), and Ctrl+U itself is refused there.
- **The transfers panel never showed a status.** `[failed]`, `[running]` and
  `[canceled]` are tview tags (unknown colour names), so the status vanished,
  and every state but running read "done": a failed backgrounded transfer
  looked like a finished one. A job waiting for a slot read "running" too; it
  is *queued* again (`ops.QueueReporter`).
- **Cancel waited out the bandwidth throttle.** `rateLimiter.wait` slept with
  `time.Sleep`, and one 5 MiB chunk at a low cap owes tens of seconds — with
  four workers, minutes, holding a transfer slot throughout. The sleep now
  answers the transfer's context.
- **S3 keys were sniffed as local files.** The editor's save and the
  cross-profile copy passed the KEY to the MIME sniffer, which `os.Open`s its
  argument: a key `Makefile` sniffed `./Makefile`, and a key naming a FIFO or a
  terminal device blocked the transfer. Keys are now typed by name only
  (`applyPutForKey`).
- **A Background press racing completion lost the outcome**: no summary, no
  notice, no bell. `Queue.Finish` now runs on the UI goroutine with the
  decision it informs. A backgrounded job's failures — which never reach a
  summary with Retry and Export — go to the activity log.
- **A failed profile open wiped its saved location.** `activeConfig` stayed set
  after `NewModel` failed, so Ctrl+Q recorded the empty browser as where that
  profile was left.
- **A `null` entry in config.json panicked at startup**, past the config-error
  path; it is now dropped on load. **A create or copy whose save failed stayed
  listed** — openable, refusing a retry as "already exists", and written by the
  next unrelated save — and a failed edit stayed in memory; all three now keep
  the in-memory list only when the write worked, and the forms stay open with
  what was typed instead of discarding it (secret key included).
  **`SaveLocation` stripped every field this build does not know** from every
  profile on each quit, though it promises to touch two; it now patches those
  two into the file's own JSON. The file is also chmodded to 0600 at startup,
  as documented (a hand-made one, or one from builds that wrote 0700, kept its
  mode until the first edit).
- **Clipboard failures were reported as success.** `CopyToClipboard` dropped
  the error, so without xclip, xsel or wl-clipboard (SSH sessions, the small
  boards this ships for) every "copied" toast was false. The links now show
  the URL itself when the copy fails; the report's button says either way; the
  `.deb` recommends the three tools.

Smaller ones:

- A cancel during the post-download verify was ledgered as a failure, offering
  a Retry that downloaded a good file again; it is now done and unverified, and
  the run reports itself cancelled.
- Cancelling a cross-profile copy while it expanded folders or probed the
  destination was reported as a failure (a backgrounded one rang the bell with
  a ✗ notice). Cancelling the checksum phase of a sync scan still opened a plan
  built from the sums gathered so far.
- An exclude naming a top-level directory (`re:^build/$`) never matched it —
  the directory-prefix test skipped the first segment — so a delete-extraneous
  plan could include the very tree it was meant to protect.
- Confirmations named a different object than they acted on when a key held a
  tview tag: the delete confirm, the duplicate finder's rows and its delete
  confirm, the version restore/delete confirms and the overwrite list now
  escape keys.
- Trash restore left its marks on the restored rows, so the next `R`, Delete
  or download in that folder resolved nothing and silently did nothing.
- An editor that exited non-zero after the file was written (`:w` then `:cq`)
  had the edit deleted with the temp file; it is now kept, and its path named.
- A download's temp name copied the target's whole name, so any valid name
  past ~232 bytes (about 78 CJK characters) failed with "file name too long".
- Tag limits were counted in bytes; S3 counts characters. The export of a
  failure list failed when the download directory did not exist yet. The
  Glacier restore message pointed at Ctrl+L, which shows no restore state.
- `ListVersions` requested the same page forever when a truncated page carried
  no new continuation marker.
- The rate and ETA counted time spent queued and answering prompts, and the ETA
  overflowed `int64` at very low rates; `listTitleBase` could dereference a
  bucket that a concurrent Up had just cleared.
- `build-deb.sh` carried on after a missing `dpkg-deb` or a failed build (and
  could package a stale binary); it now fails fast, runs from its own
  directory and sets `GOOS=linux` on the cross path. The build scripts' shebang
  was `#!/bin/env`, the `.gitignore` entry for the binary was unanchored (it
  hid new files under `cmd/s3duck-tui/`), and `make test-integration` ran the
  suite against a MinIO that never came up.

The fixes in `model`, `ops`, `session`, `config`, `ui/flows` and `ui/screens`,
and the controller's pure helpers (`dropTrash`, `dropUnder`, `excluded`,
`deleteConfirmText`, `validateTags`, the export), have unit tests. The
controller wiring — focus after Ctrl+P, the local-pane guards, the
profile-switch checks on the two dialogs, the editor's exit path, the
cross-profile cancel — has none: the controller still has no seam for it, and
no e2e scenario drives those paths yet. Both tagged suites pass against MinIO
(`alpine/minio:RELEASE.2025-10-15T17-29-55Z`): the integration suite, where the
SSE test skips for want of a KMS, and all ten end-to-end scenarios.

### Documentation that had stopped describing the code

- Remote→remote sync "has no byte progress": the gauge advances by each
  object's size as its copy is acknowledged; only progress *within* an object
  is missing. The download op passes `overwrite=true` for every planned
  download, not only updates. The version-history check is in the integration
  suite, not the e2e one.
- Testing: there are three suites, not two, and the e2e teardown keeps the
  runner image. The docs guard checks backticked paths beginning `internal/` or
  `cmd/`, which is why `model/local.go` in a heading went unnoticed. Bucket
  config and abort-uploads are leader keys as well as palette entries; the
  activity log falls back to `~/.local/state`; the options form does not
  include `last_bucket` / `last_prefix`.
- "The local pane never writes locally": a download lands in it. "The widgets
  install no key handling": the hotkey panel does. A large conflict batch's
  "scoped" listing is the whole bucket for root-level keys.

## Fixed in the 2026-10-20 review

Another read-through of the whole tree, aimed this time at what the overwrite
guard, the undo, the local pane and the config file promise. The first four
lost data or wrote where the user had not asked; the next group failed
outright, or acted on the wrong pane or profile; the rest are smaller. The
version stays 0.10.2.

- **Undo after "Skip existing" destroyed what the user had kept.** `ops.Copy`
  recorded a skipped *file* item as moved, so undoing the move "moved it back":
  it copied the kept destination — the very object the user had chosen not to
  overwrite — over the untouched source, then deleted it. The source's content
  was gone, and so was the destination the user had kept: the overwrite they
  had declined, performed in reverse. A folder move, rename or batch rename
  with a partial skip was undone wholesale the same way. A skipped file item is
  no longer recorded (nor counted as done — it is counted once, in Skipped),
  and a folder's undo entry now lists the keys the move wrote, so the kept
  objects stay where they are.
- **A local-pane upload sent the pane's whole directory.** Ctrl+Y over one
  marked file in `~` uploaded all of `~`. The upload port took a directory to
  walk, the controller handed it the directory the selection sat in, and the
  overwrite scan before it had seen only the marked keys. The port is now
  `Pusher.UploadTargets` (`model.Model.UploadTargets`) and `ops.Upload` sends
  exactly its `Files`. `Model.Upload` became `PrepareUpload`, the skip filter
  and `UploadTargets`, so the keys written are by construction the ones
  previewed — which also fixed a mismatch under prefixes holding `//` or `..`,
  where the old walk's `path.Join` cleaned segments `PrepareUpload` kept, so
  the preview promised one key and the upload wrote another. `PrepareUpload`
  now lists empty directories as `/` marker targets (the convention
  `LocalTargets` already used), `uploadKey` is gone, folder markers are left
  out of the upload's overwrite scan (`overwriteCandidates`), and the report
  counts every file ("Done: N of N"; it said 1 of N).
- **A config.json that failed to parse was replaced at startup.** `Run` →
  `Profiles` → `persistProfiles` → `WriteConfig` moved the unreadable file to
  `.bak`, wrote an empty list and cleared `LoadErr` before the "Config error"
  modal could say anything; a second corruption then overwrote the `.bak`. The
  automatic save is now `config.Params.SaveLocation(name, bucket, prefix)`,
  which never writes while `LoadErr` is set, re-reads the file and patches only
  that profile's `last_bucket`/`last_prefix` (so quitting one instance no
  longer erases profiles or bookmarks another one saved), and writes nothing
  when nothing changed. Explicit edits still go through `WriteConfig`, whose
  backup never overwrites an existing one (`config.json.bak`, then `.bak.1`,
  `.bak.2`, …) and which clears `LoadErr` only after the rename succeeded.
- **A folder copy into its own ancestor destroyed the source.** A same-bucket
  copy or move of `a/a/` to `a/` lists `a/a/a/f` and writes it onto `a/a/f` —
  a source object not yet read — and a move then deleted both, so the original
  content existed nowhere. `planFolderCopy` refused a destination *inside* the
  source, not this. `checkSelfOverlap` refuses exactly this case — only when
  some remapped key lands on a source key — in `copyKeysTracked` and in
  `PlannedCopyKeys`, so the user hears it before the overwrite prompt.

The ones that failed outright, or acted on the wrong target:

- **Uploads over 48.8 GiB failed at the last part.** Every upload body is a
  `progressReader`, which is not seekable, so the SDK never grew the fixed
  5 MiB part size, and part 10 001 failed after the rest had been sent.
  `newUploader(client, size)` picks the part size through `uploadPartSize` to
  fit 10 000 parts (`UploadFile`, and through it `UploadTargets`; `CrossCopy`).
- **Every multipart copy failed under `checksum_algo`.** `UploadPartCopy`
  cannot send a part checksum, so MinIO refused each part and AWS the
  completion. Multipart copies no longer declare an algorithm, so a copy above
  the threshold carries no additional checksum (see *Large copies*);
  single-request copies now do send the profile's.
- **Verify called every multipart object with a checksum a MISMATCH.**
  `GetObjectAttributes` returns the checksum-of-parts without the `-N` suffix,
  and the code looked for `-` in a base64 value. Composites are now recognised
  from the multipart ETag (`isMultipartETag`). SSE-KMS ETags, which are not an
  MD5 of the content, are no longer compared either (`ruleOutKMS`,
  `ChecksumInfo.KMSETag` — one extra HEAD, only when the ETag is all that is
  left), and `VerifyLocalFile` says why.
- **Single-request server-side copies sent no encryption.** Copy, move,
  rename, paste, trash and restore, metadata save, storage-class change,
  version restore and remote→remote sync all took the destination bucket's
  default, so a bucket policy requiring SSE refused them, and an SSE-KMS object
  rewritten in place was re-encrypted under the bucket default.
  `copyEncryption` now decides it on both paths: the profile's SSE always; without one, a same-bucket copy keeps the
  source's SSE and KMS key when the source was HEADed (`ObjectMeta` gained
  `SSE`, `SSEKMSKeyID`); a cross-bucket copy, or one sized from a listing or a
  plan without a HEAD, gets the destination bucket's default.
- **Replace-copies dropped three headers.** A metadata save and every
  multipart copy lost Content-Language, Expires and WebsiteRedirectLocation.
  `ObjectMeta` carries them and both paths send them.
- **A move cleared marks in the wrong pane.** Its bookkeeping (`OnMoved`) read
  `c.pane()` on the operation's goroutine — a data race, and after a Tab or a
  cross-pane paste it cleared the marks of whichever pane was active. The
  source pane is captured on the UI goroutine (`clipboard.pane`,
  `runCopyOrMove`'s `srcPane`); rename and batch rename capture theirs too.
- **A Tab before the copy/move dialog appeared changed its source.** The form
  appears after an asynchronous `ListBuckets`, and its handler read the source
  bucket from whatever pane was active by then — a move then copied and
  deleted same-named keys in the other pane's bucket. The source pane, bucket
  and scope are captured before the goroutine.
- **Listings landed in whichever pane was active when they returned.** A Tab
  mid-listing stored pane A's objects in pane B, where a delete resolved them
  against B's bucket. `updateList` captures the pane, `makeObjectMap` and
  `makeLocalObjectMap` take it, and `renderIfActive` draws only if it is still
  on screen (`swapAndFocus` re-fetches it on the way back).
- **Nothing could be marked in a local pane**: Space and Ctrl+S were gated on
  a bucket, so the documented multi-file upload was impossible. `canMark()`.
- **The keyboard froze after cancelling an undo or a batch rename during its
  last item.** The report focused a modal that Cancel had already closed, and
  tview delivered no key to anything after that. The report closures check
  `lay.IsOpen()`.
- **Retry callbacks built UI off the UI goroutine** (`go retry(items)`, for
  delete and batch rename), racing tview and `c.active`. Called inline.
- **Undo could replay against another profile.** A backgrounded move that
  finished after Ctrl+P recorded an entry that the next profile's `u` replayed
  against same-named keys. `undoOp` records its model, `Undo` refuses ("Nothing
  to undo in this profile") when it differs, `runUndo` uses it, and finishing
  an undo clears only its own entry (`consumeUndo`, since folded into
  `settleUndo`), not one a move recorded meanwhile.
- **The `~/.aws` importer misread two common shapes.** `[prod] # comment` was
  not recognised as a header, so prod's keys merged into the section above —
  importing *that* profile then authenticated as prod — and inline `#`/`;`
  comments stayed in values. A header now ends at the first `]`, and
  `stripInlineComment` drops a whitespace-preceded `#` or `;`.

Smaller ones:

- A cancelled sync or copy is reported as cancelled, not as failures whose
  "Retry failed" covered only the units in flight and silently dropped the
  undispatched ones and the deletes.
- A download where nothing survives phase 1 no longer queues for a transfer
  slot.
- Sync validates its exclude patterns (an invalid `re:` matched nothing, so a
  delete-extraneous run could delete the path it was meant to protect),
  expands `~` in the local directory, drops the profile's trash prefix from
  both remote sides (a delete-extraneous sync of the bucket root permanently
  deleted the trash), copies remote→remote with `CopyObjectSized` and the
  planned size (no HEAD per object), and no longer creates directories before
  `SafeLocalPath` has vetted a key (a `../` key made directories outside the
  local root).
- Pane comparison (`=`) compares names and sizes only, so it is symmetric: a
  same-size file used to differ only when the *left* copy was newer.
- The duplicate finder's `d` goes through the trash on safe-delete profiles
  (its confirm says which), and blocks the list behind a wait modal while it
  runs — a second `d` could delete the last copy while the dialog said "1
  other copy remains".
- Trash keys keep a leading `/` (`/abs/file` used to restore to `abs/file`).
- The editor's save guard fails closed when the HEAD before saving fails.
- A copy/move retry is keyed by the item, not its display name, which a file
  `docs` and a folder `docs/` share.
- Restoring a profile whose remembered bucket is gone lists the bucket list
  instead of leaving the profile rows on screen.
- Preview, the hexdump gutter and the version diff escape with `tview.Escape`;
  doubling every `[` was not an escape.
- Saving profile options keeps the cursor on the edited profile.
- Esc in the filter re-renders, so the list no longer stays filtered.
- The keymap parser keeps Alt in `Ctrl+Alt+<letter>`, refuses `Ctrl+`/`Shift+`
  on a named key and `Shift+` on a character with no upper case, reads
  `Shift+s` as `S`, and warns when a binding takes another action's chord
  (see *Keymap*).
- A glob `*` matches a key that contains a literal `*`.
- The leader key restores the transfer badge instead of blanking the status
  line.
- Rename with exactly one marked item renames that item, not the highlighted
  one, and clears the old mark.
- A backgrounded cut-paste clears only its own clipboard fill
  (`clipboard.gen`), not one yanked while it ran.
- `SafeLocalPath` decides containment with `filepath.Rel`, so downloading into
  `.` or `/` works (every key used to be rejected).
- Download temp files are unique per transfer, so two keys that land on one
  local path no longer interleave into one corrupted file reported as a
  success.
- `VersionFileName` treats `\` as a separator, so a key like `..\..\x.bat`
  cannot name a file outside the download directory on Windows.

Each has a unit test. The integration suite gained three — `UploadTargets`
sends exactly its list, a multipart upload with a checksum is not a mismatch,
and a multipart copy works under `checksum_algo` — and passes against MinIO
(`alpine/minio:RELEASE.2025-10-15T17-29-55Z`), where the SSE test skips for
want of a KMS.

### Documentation that had stopped describing the code

Some of the drift was renamed symbols again; most of it was claims about
behaviour — of tview, of the SDK, of S3 — that read plausibly and had never
been checked against the code or the dependency underneath:

- **Concurrency.** The goroutine table put every `SetChangedFunc` callback on
  the UI goroutine; tview runs a `TextView`'s on a goroutine of its own. The
  mutex inventory ended "anything not listed here is confined to one
  goroutine", which was false (`c.active`, `c.panes`, the `c.view.*` pointers
  and `c.model` are read from background goroutines, and three worker-local
  locks were unlisted). The throttle was "one global cap"; it is one per
  `*model.Model`. And the UI-update rule said nothing calls `QueueUpdateDraw`,
  which the shell's own pump does.
- **Integrity.** It promised that `checksum_algo` makes multipart objects
  verifiable. A multipart upload's checksum is a checksum-of-parts, which no
  whole-file hash matches — the reason the MISMATCH bug above existed — so the
  section, the duplicate finder's "closeable blind spot" and the verification
  row in *Known limitations* now say what a checksum does and does not buy.
- **Delegated credentials** "caught in `GetConfig`": with the pinned SDK that
  check cannot fire. **Region handling** described `RefreshClient` as
  AWS-only; it runs on every bucket entry for every endpoint, and its region
  is what `CreateBucket` uses.
- **Overwrite confirmation** said every remote write is checked; in-place
  rewrites and undo are not. **Streamed listings** said the context plumbing
  closed the cancellation item and that the remaining bucket-level calls are
  one round trip each; the overwrite pre-scan is still uncancellable, and
  `BucketConfig` makes four. **The failure ledger** listed five flows using
  the controller's own result type; it backed three (and is gone now).
- **The trash** "keeps its storage class"; it lands in STANDARD. **The
  palette** was said to be generated from the keymap; it is a hand-written
  list. **`make check`** does not run staticcheck. **Restore status** is shown
  by `m` and `c`, not Ctrl+L. The upload-retry row explained its safety by a
  re-read from the file that the uploader does not do (it buffers each part).
- **Stale names**, found by the same grep as last time: `transferJob`,
  `jobSnapshot`, `transferRow`, `jobSem`, `finalizeJob`, `histStack`,
  `localPaneScope`, `localDownloadPath`, `showProgress`, `c.filter` and
  `view.Field*`, plus the `modal-dups` page name and the 80x24 test screen
  (it is 80x20). The `ListObjectsStream` integration test was described as
  pinning paging and the early stop; with 12 keys in one page it can only fail
  on cancellation.

## Fixed in the 0.10.2 deep review

A second read-through of the whole tree, after 0.10.1's. The first four are
failures a user can hit — one of them fatal to the process; the rest are
places where the code and this document had stopped agreeing about what the
code does.

- **Properties over a local file crashed the app.** `ShowFileProperties` read
  `*c.pane().Bucket().Key` — and then the object's `Size` and `Etag` — without
  a `remoteOnly` guard. A local pane holds `model.File` objects but no bucket,
  no ETag and no S3 link, so `Ctrl+L` (or *Properties* in the palette) over any
  file in a local pane dereferenced nil and took the whole TUI down, losing
  every in-flight background transfer with it. Every other object action had
  the guard; this one and `PresignLink` were the two that did not. Both now
  have it, the optional fields are no longer dereferenced blind, and a
  regression test drives the local-pane path (it panics against the old code).
- **The batch-rename progress counter was a data race.** The loop wrote
  `n, label := i+1, op.label`, queued a closure reading `n`, and then wrote
  `n, err := mdl.MoveKeys(...)` — which *assigns* to the same `n`, since only
  `err` is new in that scope. The UI goroutine therefore read a variable the
  worker was still writing, and displayed the object count the move returned
  instead of the item index. Renamed apart, which is the whole fix; the
  compiler caught a second shadowing of the outer `moved` ledger on the way.
- **A version diff could exhaust memory.** See *Preview and version diff*: the
  LCS table is quadratic in lines, not bytes, so the `editMaxSize` cap on the
  bodies did not bound it. `maxDiffCells` does.
- **Folder markers written by an upload skipped the profile's write options.**
  This document said `WriteOptions` is "applied at every creation point …
  folder markers" and that "folder markers are encrypted but not typed".
  `CreateFolder` did that; the marker `PutObject` inside `Model.Upload` — the
  one that represents an empty local directory — did not. On a bucket policy
  requiring SSE, uploading a tree containing an empty directory failed with a
  policy error naming a key the user never typed. The doc described the
  intent; the code now matches it.
- **A listing that finished late could unregister the one that replaced it.**
  `listingState.end` took a `context.Context` and cleared `l.cancel`
  unconditionally, despite a comment claiming the argument was what kept it
  from retiring a newer listing. It never checked identity, so the newer
  listing's cancel func was dropped and `Esc` had nothing to cancel. Only
  `refreshMu`'s serialisation kept this unreachable. `begin` now returns a
  generation token that `end` must quote.
- **Renaming a profile could duplicate a name.** Creating and copying both
  refuse a name already in use, because the details pane and the options form
  look profiles up *by name*; the edit form did not check, so renaming one
  profile onto another's name made every name-keyed lookup resolve to the
  first of the two.
- **The controller still carried the sync scheduler the refactor had moved.**
  `splitSyncPhases`, `syncWorkerCount`, `indexedOp` and `syncWorkers` lived on
  in `internal/controller/sync.go` with tests of their own, duplicating
  `ops.SplitSyncPhases` / `ops.SyncWorkerCount` (now `TransferWidth`) — which is what actually runs.
  Two copies of a writes-before-deletes barrier, one of them dead and both
  tested, is exactly the drift the refactor existed to remove. Deleted, along
  with `getPosition` (a lookup that reported "not found" as index 0).

### Documentation that had stopped describing the code

The guard tests cover the contracts a *user* types — key bindings, action
names, profile fields, the version string — and all of those were in step.
What had drifted is the part only a reader checks: three sections of this
document still described the pre-`ops`, pre-`session` controller.

- **The mutex table listed four locks, two of which no longer exist.**
  `Controller.jobsMu` and the per-download `sumMu` (with `activeProgress` and
  `completedBytes`) went in the `jobs` and `ops` moves; `Controller.mu` was
  described as guarding the object map, the selection sets, the filter and the
  partial flag, all of which belong to `session.Pane` now — it guards
  `sortBy`/`sortDesc` and nothing else. Rewritten as an inventory of owners,
  which is what the refactor actually produced, and extended to the locks that
  were never listed (`activityMu`, `undoMu`, the shell, the ledger).
- **The goroutine table and the UI-update rule contradicted each other** two
  paragraphs apart: the table said results come back via `QueueUpdateDraw`,
  the rule said nothing calls it any more. The rule was right.
- **The download-pipeline section documented symbols that are gone** —
  `toDownload []resolvedItem`, `sum.overwritten`, `showProgress`,
  `showSummary`. The *reasoning* had survived the move to `ops.Download`
  intact (two phases, sequential questions, four workers, temp-file-then-
  rename, verify-counts-as-failure), so it was re-anchored to the names that
  run, and gained the two invariants the move added: phase 1 runs outside the
  transfer gate, and the context is checked before the dispatch `select`
  because a ready channel and a dead context make `select` a coin flip.

Worth noting what this says about the guards: a test can pin a string a user
types, but not a paragraph's claim about structure. The cheap check that found
all three was mechanical — grep every identifier the docs name and see whether
it still exists in the tree — and the half of it that generalises is now
`TestDocsOnlyNameFilesThatExist`: every backticked path beginning `internal/`
or `cmd/` (a whole token, without a `:line` suffix) in the four documents has
to resolve. It cannot see a stale *claim*, only a stale
*pointer*, but a renamed file is how most stale claims begin.

### Reviewed and deliberately left alone

- **`progressReader.Read` is still non-atomic**, unlike `progressWriterAt`. It
  is only ever read by one goroutine per transfer (the uploader reads a part
  at a time), so there is no race to fix — it stays on REFACTOR.md's open list
  as a consistency item, not a defect.
- **The transfers panel's ticker outlives a layer closed by anything but
  `Esc`.** Nothing closes it another way today; worth remembering if a second
  close path appears.
- **`searchMatch` is exercised only by tests.** Unlike `getPosition` it states
  the search predicate in one place and is the thing the test is about, so it
  stays.

## Fixed in the 0.10.1 deep review

A read-through of the whole tree. Every finding below was reproduced by a
failing test before it was fixed, and the test was re-run against the old code
to confirm it actually caught the defect.

- **Empty Trash was a silent no-op.** Its confirmation handler compared the
  pressed button against `"ok"` while `NewConfirm` offers `"OK"`, so the
  comparison never matched and the handler always took the early return. The
  dialog sized the trash, promised to remove N objects, closed on OK, and
  removed nothing — the objects kept costing storage while the user believed
  they were gone. The label was a magic string retyped at nine call sites; it
  is now `widgets.ConfirmOK`, and a source-scanning test rejects any new
  literal comparison. Note this *activated* a destructive path that had never
  once run.
- **Deleting a profile could panic the TUI.** `Params.DeleteConfig` sliced with
  an unchecked index, and it dropped the entry from the in-memory list *before*
  saving — so a failed write (read-only home, full disk) left the slice one
  shorter than the list on screen. Every profile action addresses a profile by
  row, so the next edit or delete indexed past the end. The index is now
  checked and the new list is only adopted once the save succeeded; the
  remaining row-addressed actions go through a `configAt` guard.
- **Duplicating a profile shared its bookmarks with the original.** The copy is
  made by value, so both `Bookmarks` slices pointed at one backing array. Each
  profile appended into the same spare capacity and the second write silently
  overwrote the first profile's new bookmark — both slices kept the right
  length, so nothing looked wrong. `CopyConfig` now clones the slice and the
  `Region` pointer.
- **The bookmark manager never closed when a bookmark was picked.** Its rows
  are wired before the overlay is pushed, and `rebuildBookmarkList` took the
  layer handle *by value* — capturing the nil it still held. `Layer.Close` is
  nil-safe, so the miss was silent: the jump happened behind a modal still
  covering the listing. It now takes the handle by address, the same idiom
  `escapeCloses` already used.
- **Retrying a partly-failed move replayed the original run's bookkeeping.**
  `ops.Copy.withRetry` copied the operation wholesale, so the retry inherited
  `OnMoved` — which is not only the undo ledger but also consumes the cut
  clipboard and clears the marks in the source scope. A user who retried a
  backgrounded paste after yanking something else had that new clipboard wiped.
  The callback is now cleared, which is what its own comment had always
  claimed. The cost, stated there: a retry's moves are not added to the
  one-step undo.
- **Profile-list mutations raced the UI.** Copy and delete rewrote
  `c.params.Config` from a background goroutine while every profiles-screen
  handler read it. Both now run inline on the UI goroutine the done handler is
  already on — which is what every other `WriteConfig` call site does, a save
  being one small local file.
- **Esc stopped closing ten dialogs.** Found while auditing REFACTOR.md's
  "226 raw page calls → 0" claim, which had only ever been counted over
  `internal/controller`. Every dialog constructor in `internal/ui/widgets`
  still carried an Esc handler calling `Pages.RemovePage("modal")` — a page
  name from before overlays were handles. The shell names every overlay
  `layer-N`, so the call removed nothing and Esc did nothing in the profile
  forms, rename, search, batch rename, copy/move, sync, metadata, storage
  class and create dialogs. Each stayed usable through its Cancel button, so
  nothing failed; only a user pressing Esc would notice. No form or
  dialog constructor in the widgets installs key handling any more — overlay
  lifetime belongs to whoever pushed the layer (the hotkey panel, which takes
  an `onClose`, is the one exception) — and the controller wires
  `escapeCloses` at each call site. The
  copy/move dialog turned out never to have had Esc wired at all, which the
  new guard caught rather than the audit.

Test coverage added alongside: the integration suite gained a controller half
(`internal/controller/integration_test.go`) covering the flows the app
*composes* rather than the calls it makes — a full sync in both directions
including delete-extraneous and the exclude guard, and safe delete's round trip
through the trash. The model half gained the browsing and housekeeping calls
that had no server-backed test at all: the recursive prefix delete, the
delimited listing navigation is built on, folder markers, download resolution,
presigned links, incomplete-upload cleanup, bucket config, public-bucket
policy, and `RefreshClient`'s fail-safe contract. Both halves were verified
re-runnable against a persistent server.

## Fixed in the 0.8.0 follow-up review

A second review pass, this one over the 0.8.0 work itself — the deep-review
fixes below plus the two features. All found by reading the new code and by the
integration suite:

- **A large metadata save dropped the object's tags.** `CopyObject` carries
  tags along even under `MetadataDirective=REPLACE`, but the multipart path
  only re-applied them for plain copies — so a metadata edit on an object over
  the threshold silently lost them. Tags are now re-applied on every multipart
  copy, and read from the source *version* (a version restore was reading the
  current object's tags).
- **A failed completion leaked the upload.** Only a failed *part* aborted the
  multipart upload; a failed `CompleteMultipartUpload` left it open with its
  parts accruing storage charges.
- **A skipped upload reported the wrong progress.** `Upload` filtered skipped
  files inside its send loop but had already totalled every walked file, so the
  gauge counted bytes that were never sent and the per-file index counted files
  it skipped. The filter now runs before the totals, through a shared
  `uploadKey` helper so it cannot drift from `PrepareUpload`'s keys. (It did
  drift anyway, under prefixes holding `//` or `..`; the 2026-10-20 review
  removed the second derivation instead — `Upload` now sends `PrepareUpload`'s
  own targets — and `uploadKey` is gone.)
- **A conflict scan could enumerate a whole bucket.** Keys at the bucket root
  share no common prefix, so a paste of more than a handful of loose files
  listed everything. Folder candidates now use a `MaxKeys=1` probe, plain keys
  are probed concurrently up to a higher limit, and only genuinely large
  batches fall back to a listing of their common prefix — which, for keys at
  the bucket root, is still the whole bucket.
- **A fully-skipped batch rename recorded an undo entry** pointing at a
  destination that was never written.

## Fixed in the 2026-08-11 deep review (0.8.0)

Four parallel review passes over the whole tree; every finding was verified against the code before fixing. The criticals, compressed:

- **Filter deadlock** — the filter's `SetChangedFunc` called `renderList` (→ `QueueUpdateDraw`) inline from the event loop; the first character ever typed into `/` froze the app. Now dispatched on a goroutine.
- **Download path traversal (zip-slip)** — keys with `..` segments escaped the download directory in both the controller's path derivation and `DownloadTarget`. All local paths now go through `SafeLocalPath`, which rejects escapes loudly.
- **Overwrite pre-delete** — "Overwrite" removed local files at prompt time, before the transfer (possibly queued for minutes) moved a byte; a cancel lost them all. Downloads now land in a temp file renamed over the target on success only.
- **Wrong-profile transfers** — queued/backgrounded transfers read `c.model` lazily; opening (or merely Ctrl+V-verifying) another profile swapped the client under them, sending writes to a same-named bucket in the wrong account. Every transfer flow captures the client at entry; `CheckProfile` uses a throwaway client.
- **Cross-profile clipboard/undo** — `Duck` now clears both; a paste/undo after a profile switch executed against the new endpoint with the old names (a cut-paste even *deleted* from it).
- **Move deleted uncopied objects** — `MoveKeys`' delete phase re-listed the source prefix after the copy, sweeping up objects written in between (e.g. by a backgrounded upload during a rename). It now deletes exactly the keys it copied.
- **Symlinked roots walked empty** — `filepath.Walk` lstats its root, so uploads/syncs on a symlinked directory saw zero files with a nil error; with delete-extraneous a sync then planned deleting the whole destination. All walks go through `walkFollowingRoot`.
- **Empty-list panic** — `getSelectedObjectName` indexed an empty buckets list (Ctrl+L/W/G with no buckets crashed the app).
- **Config wipe** — `WriteConfig` truncated in place (a crash mid-write corrupted every profile) and, after a failed load, the next save overwrote the corrupt original with the in-memory (empty) list. Now write-temp-then-rename, with the unreadable original preserved as `.bak`.
- **Edit lost-update** — saving from `$EDITOR` blindly PUT over whatever the object had become; now guarded by an ETag compare, and a refused/failed save keeps the edited temp file.

Also fixed: attribute stripping on edit/cross-copy (Cache-Control & friends, storage class, tags); the dup-finder presenting the *next* group's members after a dissolve (plus its cross-goroutine slice race); async `c.error`/`c.success` destroying open forms (own page name); the profiles screen hijacking the Delete key inside forms; cross-profile copy totals computed from a wrong-keyed lookup and its stranded progress modals; the sync form losing everything when the Browse picker was canceled; downloads resolving folders on the UI goroutine (freeze) and swallowing resolution errors; the summary reporting against the pre-skip total; `Up()` skipping a level on empty path segments; folder create accepting `/`, `.` and `..`; paste with destination == source; phantom marks left in the source scope after a cut-paste; a cut consumed even when the paste failed; tview-tag-like object names recolouring rows; duplicate profile names accepted; `"amazon"` substring matching custom endpoints as AWS; the 5-second `ListBuckets` deadline; and `NewModel` swallowing config errors.


---

## Building and packaging

### Full release build (hermetic, Docker)

```
make all
```

builds every artifact inside a pinned builder image and needs nothing on the
host but Docker:

| Output | Where |
|---|---|
| binaries: linux amd64 (+static), arm64, armv7, riscv64; freebsd amd64; darwin amd64/arm64; windows amd64 `.exe` | `dist/` |
| `.deb`: amd64, arm64, armhf, riscv64 | `build/` |
| `.rpm`: x86_64, aarch64, armv7hl, riscv64 | `build/` |
| FreeBSD `pkg(8)` package (amd64, any FreeBSD release) | `build/*.pkg` |
| Windows NSIS installer (Program Files, Start menu, optional PATH, uninstaller) | `build/*-setup.exe` |

Every other target (`make build`, `check`, `debs`, a single platform …) runs in
the same image; `make help` lists them. `NATIVE=1` runs one on the host
instead, which then needs Go and, for the packages, `dpkg-deb`, `rpmbuild` and
`makensis`.

What makes it hermetic: the Go image is pinned by digest, apt installs exact
versions from a fixed `snapshot.debian.org` date, Go modules are downloaded and
verified against `go.sum` when the image is built, and the build itself runs
with `--network none`, `GOPROXY=off` and `GOTOOLCHAIN=local`, as the invoking
user (outputs are not root-owned). Only `make tidy`, whose job is to resolve
modules, gets a network. Timestamps come from `SOURCE_DATE_EPOCH` (the last
commit's time), so a rebuild gives the same bytes. The dependencies are pinned
in `go.mod` / `go.sum`, `staticcheck` among them as a Go tool.

The recipes live in `packaging/` (`Dockerfile`, `build.mk`,
`rpm/s3duck-tui.spec`, `freebsd/mkpkg.sh`, `windows/s3duck-tui.nsi`).
`SHA256SUMS` covers every artifact, and `make manifests` writes Homebrew, AUR
and Scoop files from it. The packages install the shell completions.

The three `build-*.sh` scripts below are apart from all this: they build with
the host's own Go.

### Plain build

```
go build ./cmd/s3duck-tui
```

Statically linked (no libc dependency):

```
go build -ldflags "-linkmode external -extldflags -static" ./cmd/s3duck-tui
```

### Building a deb package

What it takes: Go (the version `go.mod` names) and `dpkg-deb`,
which ships with `dpkg` on any Debian or Ubuntu system. `build-deb.sh` links a
native-architecture binary statically through the C toolchain, so it also
wants `build-essential`; cross-architecture builds, and the Makefile's `deb-*`
targets, build with CGO off and need nothing more.

```
sudo apt-get install dpkg build-essential
```

Build (amd64 by default):

```
./build-deb.sh          # amd64
./build-deb-arm64.sh    # arm64
./build-deb.sh riscv64  # riscv64
```

Or via the Makefile, which builds all four:

```
make debs
```

### Building a FreeBSD binary

```
GOOS=freebsd GOARCH=amd64 go build ./cmd/s3duck-tui
```

### Building for RISC-V (LicheeRV Nano)

CGO is off for every cross target, so riscv64 needs no extra toolchain:

```
make licheerv           # static binary into dist/
make deb-riscv64        # riscv64 .deb into build/
./build-licheerv.sh     # same binary, standalone script
```

---

## Feature reference

The full feature list. Sections named in *italics* (*Configuration*, *Command line*, *Themes*, *Custom commands*, *Notifications*, *Action names*, …) are in [CONFIGURING.md](CONFIGURING.md).

1. Multi-profile support (create / edit / delete / clone / verify)
2. Bucket browsing with folder-style navigation (delimiter `/`), a live in-listing name filter (`/`, narrows as you type — plain text, `*.glob` or `re:regex`), and recursive search under the current prefix (Ctrl+F, same query syntax) whose results jump straight to the matching object. Listings are **streamed page by page** with a live count, stop on `Esc`, and cap at 20 000 objects per level, so a prefix with a hundred thousand keys is browsable instead of a hang
3. Bucket creation (private or public-read) and deletion
4. Folder creation (zero-byte `prefix/` markers)
5. Recursive download of files and folders with **parallel downloads** (4 objects at a time, or the profile's `transfer_workers`): overwrite conflicts are resolved sequentially first (Overwrite / Skip / Overwrite All / Skip All / Cancel), then approved objects download concurrently — each into a temp file of its own, renamed over the target only once the download fully succeeded and is the size the object was listed at (a large one interrupted part-way is resumed next time, see 64), so a canceled or failed run never destroys local data; live progress shows the active file names, combined byte progress, and **transfer speed + ETA**. Files land in the local pane when one is open, else in the profile's `download_dir` (a leading `~` is expanded), else in a directory you pick
6. Multi-select for batch download, copy, move, rename and **delete** (Space, Ctrl+S all, Ctrl+X none), plus Midnight Commander's **mark by pattern** (`+`), **unmark by pattern** (`-`) and **invert marks** (`*`). The pattern is the filter's query syntax (text, `*.glob`, `re:regex`) matched against the names shown, it acts only on what the filter lets through, and folders are left alone unless *Include folders* is ticked — a folder mark is a recursive one
7. Upload with a built-in, icon-styled local filesystem browser; preserves directory tree, creates markers for empty folders, and sends exactly the keys the overwrite check was shown. Every uploaded object gets a **derived Content-Type** (extension table first, content sniff for extensionless files), so a bucket serving a site over HTTP does not answer `application/octet-stream` to everything
8. Bucket / folder size summary (Ctrl+G)
9. Object properties (size, ETag, storage class, last modified) in the side panel; presigned (time-limited) share links for private objects (Ctrl+W, or the "Presign Link" button in properties — 15m / 1h / 24h / 7d, capped at the SigV4 7-day max)
10. Profile cloning (Ctrl+Y on the profiles screen) and system-clipboard copy of a presigned link (Ctrl+W) or an operation report. On Linux the clipboard needs `xclip`, `xsel` or `wl-clipboard` (the `.deb` recommends them); without one the copy says it failed and shows the link to select by hand
11. Server-side copy / move / rename, recursive for folders, multi-select aware, **cross-bucket** (pick any destination bucket) with live object rate + ETA (Ctrl+Y copy, Ctrl+T move, Ctrl+R rename)
12. **Dual-pane (Midnight Commander style)** layout (Ctrl+O toggle, Tab to switch panes); copy/move defaults its destination to the other pane
13. **Batch / pattern rename** of multiple marked objects (Ctrl+R with >1 selected): `{name}` / `{ext}` / `{n}` tokens plus an optional find→replace
14. **Bookmarks** of bucket+prefix locations per profile (Ctrl+B) and **back/forward navigation history** (`[` / `]`, or Alt+←/→)
15. **Command palette** (Ctrl+K) — fuzzy launcher over a hand-picked list of most browser actions
16. **Per-profile bandwidth throttle** (`max_bytes_per_sec`) capping combined upload/download throughput
17. **Background transfer queue** — downloads/uploads can run in the background (the progress modal has a **Background** button); a transfers panel (`t`) shows each job's state (running / queued / done / failed / canceled), live progress/speed/ETA, cancel, and clear, with at most 2 byte-transfers running at once — the rest wait as *queued*
18. **Object clipboard** — yank/cut objects (`y`/`x`) and paste (`p`) into any folder or the other pane (cross-bucket aware)
19. **Undo** the last move/rename (`u`), in the profile it happened in; objects a "Skip existing" left alone stay where they are
20. **Search across all buckets** (checkbox in the Ctrl+F prompt); results jump straight to the matching object in its bucket
21. **Abort incomplete multipart uploads** (`, m`) and a **bucket dashboard** (`, b`): region, versioning, default encryption, object lock, public access block, tags, lifecycle rules, replication, CORS, website hosting, event notifications, access logging and the bucket policy, read in parallel. Each section says whether it is configured, unset, **not supported by this endpoint** or **access denied** — never a default it could not confirm. `t` edits the bucket's tags (refused when it carries `aws:` system tags, which a rewrite would lose), `e` / `d` edit and delete the lifecycle and CORS rules, `v` turns **versioning** on or suspends it (behind a confirmation that says what each means; refused when the state could not be read or MFA delete is on), `r` reloads. Both are also in the command palette
22. **Operation activity log** — the current session in-app (`, a` or the palette), and a persistent copy on disk (see 48)
23. **Sync** (Ctrl+E) — mirror in any of four directions: local → remote, remote → local, **local ⇄ remote** (two-way, see *Two-way sync*), or **remote → remote** (bucket/prefix to bucket/prefix, server-side copies). Always preceded by a mandatory dry-run plan (create / update / delete, per-file reason, total bytes); optional deletion of extraneous objects at the destination. Applied by a worker pool (4 wide, or the profile's `transfer_workers`), writes before deletes. **Exclude patterns** filter both sides before the diff (`node_modules, *.tmp, re:^\.git$`): plain text is a case-insensitive substring tested against the relative path and each of its segments (plain `.git` would also exclude `.github/`), `*` / `?` make a glob, `re:` a regex. The list is split on every comma, so a regex cannot contain one, and a pattern that does not compile stops the run instead of matching nothing. An optional **checksum comparison** replaces size+mtime with real content comparison. A symbolic link to a file is synced as that file; a link to a directory (or a dangling one) is not followed, and paths under it are left out on both sides, as an exclude would leave them
24. **AWS credentials, delegated or static** — name a `~/.aws` profile and the AWS SDK resolves it on every use, which makes **SSO, assume-role and `credential_process` profiles work and stay refreshed** (a stored session token cannot). Static keys with an optional `session_token` still work; `Ctrl+I` on the profiles screen imports either kind from `~/.aws/credentials` / `~/.aws/config`
25. **Sort** the listing by name / size / date, ascending or descending (`s` cycles the key, `S` reverses); **refresh** with `r` or F5
26. **Object versioning** (`v`) — full history for the selected object including delete markers; restore an old version as current (a copy to the top of the history, so nothing is lost), download any version, or permanently delete one
27. **Object metadata & tags** (`m`) — edit Content-Type / Cache-Control / Content-Disposition / Content-Encoding and `x-amz-meta-*` pairs, plus the object tag set; only the halves you actually changed are written
28. **Storage class & Glacier restore** (`c`) — move an object between storage classes in place (metadata preserved) and request a temporary restore of an archived object, with days and retrieval tier; restore state is shown in the metadata (`m`) and storage-class (`c`) dialogs, and every restore is **tracked** (see 52)
29. **Retried uploads** — the multipart uploader now backs off and retries transient failures instead of failing the whole transfer on one blip, and grows its part size with the file so S3's 10 000-part limit no longer fails an upload above 48.8 GiB at its last part
30. **Listing columns** — size, modified date and storage class alongside the name, so the sort keys order by something visible. The layout follows the pane width: columns drop (class → date → size) rather than squeezing names into uselessness, and re-flow on terminal resize
31. **Edit in `$EDITOR`** (`e`) — open a small text object in your editor (the TUI suspends while it runs) and save straight back to the bucket; Content-Type, Cache-Control and friends, user metadata, storage class and tags are all preserved. If the object changed on the server while you edited — or cannot be confirmed unchanged, because it was deleted or the check failed — the save is refused and your version is kept in a temp file (the error names it). Guarded by a 1 MiB cap and a binary sniff
32. **Cross-profile copy** (`>`) — copy the marked objects or folders to a bucket in a *different profile*, streamed through the client (GET here → PUT there), so the two sides can be entirely different endpoints (MinIO → AWS, provider migration). Content headers, metadata and tags ride along (storage class deliberately not — class names aren't portable across providers); runs as a cancellable background transfer
33. **Duplicate finder** (`D`) — scan the current prefix recursively and browse groups of identical objects (matched by size + ETag), ordered by wasted bytes; reveal any copy in the browser or delete it with a confirmation (into the trash on a safe-delete profile). The oldest copy is marked as the likely original
34. **Pane comparison** (`=`) — read-only diff of the two dual-pane bucket locations by name and size (left-only / differs / right-only), answering "are these two prefixes actually the same?" without transferring anything
35. **Overwrite confirmation for remote writes** — rename, batch rename, copy, move, paste, upload, cross-profile copy and restore-from-trash all check the destination first and name what they would replace, offering **Overwrite**, **Skip existing** (when that still leaves something to do) or **Cancel**; an upload's empty-folder markers replace no content and are not counted. Skipping a destination on a *move* leaves the source in place too, so nothing is ever deleted without having been written somewhere. Sync is exempt: its dry-run plan already lists every update before anything moves
36. **Copies above 5 GiB** — every server-side copy (copy, move, rename, paste, trash and restore, storage-class changes, metadata saves, version restores, remote → remote sync) falls back to a concurrent multipart part-copy past the size where a single-request S3 copy is rejected, carrying content headers (Content-Language, Expires and the website redirect included), metadata and tags across, encrypted by the same rule as a single-request copy (see `sse` under *Configuration*). Such a copy carries no additional checksum: `UploadPartCopy` has no way to send one
37. Custom endpoints and self-signed TLS support (`ignore_ssl`)
38. **Local pane** (`l`; pressed in the local pane, it closes it) — point one dual-pane side at a directory and browse it with the same columns, sort, filter and multi-select as a bucket; `Ctrl+Y` from it uploads exactly the marked files and folders to the other pane's prefix, and `Ctrl+Y` (or `Ctrl+D`) from the remote side downloads into that directory. The local pane never deletes, renames or creates: it is a transfer endpoint, not a file manager. Actions that only mean something against an object — properties, presigned links, versions, metadata, Ctrl+U and the rest — say so instead of acting on the local file, and back/forward history does nothing there
39. **Usage browser** (`G`) — one recursive listing, then drill down through the prefix tree by size: share bars, object counts and a **storage-class breakdown** at every level, `g` to jump to any node in the browser. The flat top-10 summary (Ctrl+G) now discloses what it folded away instead of truncating silently
40. **Preview** (`P`) — read-only look at the head of any object through a **ranged GET**, so previewing a 40 GiB log costs one small request. The head is shown the way it reads best: **gzip and zstd** are decoded on the fly (a `.gz`/`.zst`/`.tgz` gets a 256 KiB window, since a compressor's first block can be larger than 64 KiB), **JSON** is pretty-printed (a truncated head is re-indented token by token, and labelled as not validated), **CSV/TSV** become aligned columns with the header highlighted (up to 64 columns; a wider head is shown as text), and a **tar** (or `.tar.gz`) lists its entries like `tar tv`. Binary content is a hexdump; `r` switches between the formatted and the raw text, and `e` hands the object to the editor. It pages through the whole object from either end, searches the page (`/`) and follows an object that is still being written (`F`)
41. **Version diff** (`D` in the version browser) — unified diff of any old version against the current one. Bounded by line count rather than by bytes (the comparison is quadratic in lines): a pair too large to diff in memory is declined with both counts named, rather than taking the app down
42. **Read-only profiles** — a per-profile flag that refuses every mutating action, and a header that always names the open profile, its endpoint and its read-only state, so "which account is this?" is answerable without leaving the browser
43. **Safe delete (trash)** — a per-profile mode where delete, from the browser or the duplicate finder, becomes a server-side move into `.s3duck-trash/<timestamp>/`; `R` restores objects to the keys they came from — through the same overwrite confirmation as any other remote write, since the original key may hold something newer by then. Deleting a whole bucket, a version or something already in the trash, and emptying the trash, are real deletes; a sync leaves the trash prefix out of both sides, so its delete-extraneous pass (whose deletes are real) never reaches it
44. **Checksums** — ask S3 to verify a `CRC32C` / `CRC32` / `SHA256` / `SHA1` checksum on writes (all but copies above 5 GiB), verify a downloaded file against it automatically or on demand (`V`), and get a straight answer where no comparison is possible: a multipart object is checked by repeating its part split, and what cannot be compared (the ETag of an SSE-KMS object) is reported as not verifiable rather than as a mismatch. Optional per-profile **server-side encryption** (SSE-S3 / SSE-KMS)
45. **Retry failed / export list** — download, upload, copy, move, paste, sync, delete, batch rename, purge and bulk metadata / tag / storage-class edits keep their failures and can write the full list to a file instead of showing the first eight and forgetting the rest; all of them but upload, which stops at its first error, also offer **Retry failed** for exactly those units. Restore from the trash exports but does not retry; cross-profile copy names the first eight failures and offers neither, and undo lists its failures with neither. A job you sent to the background never shows that report, so its failures are written to the activity log instead
46. **Background transfer notices** — a header badge while transfers run, plus a transient notice, a terminal bell and a **desktop notification** when a backgrounded one finishes, or a tracked Glacier restore becomes readable (none for a job you cancelled); no modal steals focus from what you moved on to. **Quitting** while transfers run asks first, then cancels them and lets each clean up (partial files removed, unfinished uploads aborted) before exiting. Notifications go through `notify-send` / `osascript` on a desktop, or through the terminal itself (OSC 9 / OSC 777) — see *Notifications*
47. **Configurable keymap** — every browser-screen action has a name (see *Action names*) and can be rebound in `~/.config/s3duck-tui/keys.json`, with a **leader key** (`,`) opening a second namespace; the in-app hotkey panel is generated from the live keymap, so it cannot drift from what the keys do
48. **Persistent activity log** — operations are recorded in `~/.local/state/s3duck-tui/activity.log` (rotated at 2 MiB) alongside the in-session view, multi-item deletes, copies, moves and syncs as one line of counts rather than one per key; and each profile reopens where it was last browsing (saved on `Ctrl+P` and on quit)
49. **Diff against the local copy** (`, d`) — line diff of the highlighted object against the file next to you in the local pane (by name), or where a download would have put it; when neither exists, the path is asked for. `n` / `N` jump between changes. Two files that differ only in line endings are said to, rather than shown as identical; binary files are compared by bytes. Both sides are capped at 1 MiB — for anything larger, `V` compares checksums
50. **Download as one archive** (`, z`) — the marked items, or the highlighted one, streamed into a single **.tar.gz** or **.zip** (already-compressed files are stored, not deflated again) with entry names relative to the folder being browsed. No object is staged on disk. An object that cannot be read (access denied, an archived Glacier object) is left out and reported; one that fails mid-transfer abandons the archive rather than leave a corrupt file under the final name, which is only written once every entry is in. Runs as a transfer like any download: background, cancel, failure list
51. **Parallel transfers per profile** (`transfer_workers`, on the options form) — how many objects one download or one sync moves at a time, 1–16 (default 4)
52. **Glacier restore tracker** (`, r`) — every restore requested with `c`, or seen in progress there, is remembered (in `~/.local/state/s3duck-tui/restores.json`, so the wait survives quitting), checked with a HEAD every minute while its profile is open, and announced with a notice and the bell when it becomes readable. The listing's class column shows `restoring` / `restored`. The panel lists every tracked restore with its tier, expiry and last check; Enter reveals the object, `r` checks now, Del forgets one, `c` clears the finished ones
53. **Profile export** (`x` on the profiles screen) — the highlighted profile as an AWS CLI profile (`~/.aws/config` + `credentials`, with `endpoint_url` and path-style addressing for a custom endpoint), an `mc alias set` command, or an rclone remote; `f` switches format, `c` copies, `w` writes it to a file. **Secrets are never exported**: the secret key and session token are placeholders, and a profile delegating to `~/.aws` exports the delegation (rclone's `env_auth` + `profile`) instead of keys
54. **Command line** — `s3duck-tui -p prod s3://logs/2026/10/` opens a profile straight at a bucket and folder (or, for an object key, its folder with the object highlighted); `--config` picks another profile file, `--version` / `--help` print and exit. See *Command line*
55. **Go to** (`g`) — type `s3://bucket/key`, `/key` (from the bucket root) or a path relative to the current folder (`..` works); inside a bucket the box starts with the current location as a URI, so editing its tail is the usual move (on the bucket list it starts empty, and a path's first segment is the bucket). A key without a trailing slash opens as a folder if anything lives under it, otherwise as an object in its folder
56. **Copy `s3://` URI** (`, c`) — of the marked items (one per line), the highlighted one, or on `..` the folder being shown; the form `aws s3`, `s5cmd` and this app's own `g` take
57. **Presigned upload link** (`, p`) — a time-limited PUT URL (15m / 1h / 24h / 7d) that lets someone without credentials deliver one file with `curl -T FILE '<link>'`. The key starts as the highlighted object (replacing it, which the result says) or the current folder; refused on read-only and anonymous profiles. The link is not written to the activity log
58. **Anonymous profiles** — a profile option for public buckets (open datasets): requests are sent unsigned, the bucket list is the names you give it (S3 has no anonymous bucket listing), and `g` reaches any other public bucket. The region comes from `HEAD`, which answers unsigned; `Ctrl+W` copies the object's plain URL; `Ctrl+V` checks each named bucket answers. The header shows `[ANONYMOUS]`
59. **Purge versions** (`, X`, or `v` with several items marked) — on a versioned bucket an ordinary delete only adds a delete marker, so nothing is freed; a purge deletes stored versions by ID. *Every version* removes the keys for good, history included; *Old versions only* keeps what each key reads as now (an object, or "deleted") and removes its older versions and old delete markers. The selection's versions are listed first, and the confirmation states the keys, versions, bytes and markers that go — and that it is permanent: no trash, undo or history can bring them back. It runs as a job (Background, Cancel, Retry failed for exactly the versions refused). **Deleting a bucket** now purges it the same way first, so a versioned bucket with history can be removed at last; its confirmation says so
60. **Deleted objects** (`, D`) — the keys under the current folder whose latest entry is a delete marker: an ordinary listing cannot show them, which is what left undelete unreachable. Each row says when it was deleted and what undelete brings back; Space marks, `u` / Enter undeletes (removes just the marker, so the version beneath is current again), `v` opens the key's version history. Capped at 5 000 keys; open a deeper folder for more
61. **Bulk metadata, tags and storage class** — `m` and `c` with more than one item marked, or a folder chosen, act on every object in the selection (folders expanded, the trash left out): one form, one confirmation, one job. The metadata form says what to change rather than showing values — blank keeps each object's own Content-Type and Cache-Control, metadata and tags are set or removed by key and merged into each object's set — and objects already in the asked-for state are skipped. `c` sets one class for all, or requests a restore of the archived ones (each tracked)
62. **Buckets by name when listing is denied** — a key scoped to some buckets is often refused the bucket list. The bucket screen then shows the buckets the profile knows of (its last location, its bookmarks) instead of an error, and `g s3://bucket/` opens any other
63. **Dual panes on different profiles** (`, o`) — point the other pane at any profile, opening the dual layout if needed; it lands where that profile was last browsing. Each pane is its own account: Tab switches which one every action, guard (read-only, safe delete) and the header use, the pane titles name their profile when the two differ, and each profile remembers its own location. Between panes on different profiles, Ctrl+Y copies and Ctrl+T moves by streaming the objects through this machine (a move deletes each source object only once its copy has landed; there is no undo for it), `=` compares each side through its own account, and a clipboard paste across accounts is refused rather than run against a same-named bucket
64. **Download resume** — a download of 8 MiB or more that is cancelled, fails, or is interrupted by quitting keeps the bytes it has in a hidden partial file beside the target (`.name.<hash>.s3duck-part`, with a small `.s3duck-resume` record of the object and its version). The next download of the same object picks up where it stopped — a ranged GET pinned to that version with `If-Match`, so bytes of two versions are never mixed — and an object that changed meanwhile starts over. Every large download is pinned the same way, so one replaced mid-download fails instead of arriving as a mix. Partial files are left out of the local pane, uploads and sync
65. **Export a listing** (`, e`; `x` in the search results and the usage browser) — the rows on screen, filter and sort applied, written as CSV or JSON into the download directory: bucket, key, type, size, modified time (RFC 3339, UTC), storage class, ETag, and for usage rows the object count. Keys with commas, quotes or newlines stay one CSV record; a CSV cell that a spreadsheet would run as a formula (`=`, `+`, `-`, `@`) is prefixed with `'` — the JSON is verbatim
66. **QR codes for links** — every presigned link (Ctrl+W, the "Presign Link" button, an anonymous profile's plain URL) ends on a dialog with a **QR code** button, and the upload-link panel (`, p`) shows one on `q`: the link drawn in half blocks, black on white whatever the theme, for a phone camera — the way out of an SSH session that has no clipboard. A code too big for the terminal is refused with the size it needs rather than drawn cut off. `presign --qr` does the same on the command line
67. **New object from `$EDITOR`** (`n`) — name a key (the box starts at the current folder), write it in your editor, and it is uploaded with a Content-Type derived from the name and the profile's encryption and checksum settings. It only ever creates: an existing key is refused before the editor opens and checked again before the upload, and a refusal after the editor ran keeps your text in a temp file the error names. An empty file creates nothing
68. **Image preview** — `P` on a PNG, JPEG, GIF, WebP or BMP (by name, or by the Content-Type the server reports) draws the picture in the TUI in 24-bit half blocks, refitted as the window resizes. Where the terminal speaks a graphics protocol — **Kitty** (kitty, Ghostty, WezTerm, Konsole), **iTerm2** inline images or **Sixel** (foot, mlterm, Windows Terminal) — `f` shows it at full resolution with the TUI suspended. Detection is by what the terminal announces; `S3DUCK_IMAGE_PROTOCOL=kitty|iterm|sixel|none` overrides it (inside tmux, where graphics need passthrough, it defaults to none). Images are fetched whole, up to 32 MiB, and anything declaring over 50 megapixels is refused before it is decoded
69. **Colour themes** — `default`, `terminal` (the terminal's own background), `light`, `solarized-dark` and `gruvbox`, picked with `--theme`, `S3DUCK_THEME` or `~/.config/s3duck-tui/theme.json`, which can also recolour any of the named colours. A theme is a palette applied where cells reach the terminal, so every screen, dialog and inline colour follows it (see *Themes*)
70. **Headless commands** — `ls`, `cat`, `cp` (local ⇄ S3, stdin → S3 and S3 → S3, `-r`, `-n`), `mv`, `rm`, `presign`, `stat`, `du`, `find` (with `--json`), `sync`, `profiles` and `completion` run against a stored profile without the TUI, for scripts and cron: same credentials (SSO and assume-role included), throttle, write options and read-only guard; `rm` on a safe-delete profile needs `--permanent`. Progress goes to stderr, data to stdout, and the exit status is 0 / 1 / 2 / 130 (ok / failed / usage / interrupted). See *Command line*
71. **Custom commands** — `~/.config/s3duck-tui/commands.json` adds your own "open with" actions: a shell command with `{uri}`, `{key}`, `{url}` (presigned), `{local}` (downloaded to a temp file first) and their plural forms, run in the terminal, in the background or with its output shown, on a key, a leader key, or from the palette (see *Custom commands*)
72. **Two-way sync** — the sync form's *local ⇄ remote* direction remembers what both sides looked like after the last run, so it copies each change the way it went, propagates deletions when asked, and lists edits made on both sides as conflicts (leave them, newer wins, local wins or remote wins)
73. **AccessDenied explained** — a 403 names the IAM action the call needed, the identity it ran as (`sts:GetCallerIdentity`), the resource, and the likely cause when AWS says it (SCP, resource policy, permissions boundary, session policy, VPC endpoint, KMS); expired or wrong credentials and clock skew are named too. The headless commands say the same in one line
74. **Log preview** — `P` on an S3 server access log, ALB log, CloudFront log, CloudTrail JSON or a combined/common web server log shows it as columns with a status tally instead of raw lines; `r` still toggles raw
75. **Saved sync jobs** — the sync form's *Save job…* stores its answers under a name in the profile; `, j` or the palette re-runs one (plan first, as always), and `s3duck-tui sync --job NAME` runs it from cron. `s3duck-tui sync SRC DST` does the same ad hoc, two-way included (see *Headless commands*)
76. **Object access** (`, A`) — who can read an object, canned ACLs for one or many, and *Find public objects* in the palette
77. **Object Lock** (`, l`, or `l` in the version history) — retention and legal holds, with protected versions marked in the history and announced before a purge
78. **Lifecycle and CORS editors** (`e` in the bucket dashboard) — JSON in `$EDITOR`, checked, explained in words and shown as a diff before it is saved
79. **Resumable uploads** — an interrupted upload of 64 MiB or more sends only what is missing the next time
80. **Query conditions** — `size:>1G age:>90d class:GLACIER *.log` in the filter, search, marks and `find --where`
81. **Mouse** (`--mouse`) — click, double click, wheel, and column headers that sort; off by default
82. Linux (amd64/arm64/armv7/riscv64), FreeBSD and macOS / Windows builds (statically linkable)
