# S3Duck-TUI — Feature Roadmap and Technical Design

Proposed next features, grouped into tiers that can be executed one step at a
time. Each step is sized to be one reviewable change (one PR / one commit
series) that leaves `main` releasable.

Written against `main` at `2d04324` (2026-12-28). File and symbol names below
were checked against that tree; anything marked **verify** is an assumption
about an external dependency that should be confirmed before the step starts.

- [1. Where the project stands](#1-where-the-project-stands)
- [2. Gaps found](#2-gaps-found)
- [3. Roadmap at a glance](#3-roadmap-at-a-glance)
- [4. Rules every step follows](#4-rules-every-step-follows)
- [Tier 0 — Foundations](#tier-0--foundations)
- [Tier 1 — Quick wins](#tier-1--quick-wins)
- [Tier 2 — S3 capability gaps](#tier-2--s3-capability-gaps)
- [Tier 3 — Scale and insight](#tier-3--scale-and-insight)
- [Tier 4 — Stretch](#tier-4--stretch)
- [5. Considered and not proposed](#5-considered-and-not-proposed)

---

## 1. Where the project stands

S3Duck-TUI is a mature client: 76 entries in the feature reference
([DESIGN.md](DESIGN.md#feature-reference)), about 69 000 lines including
tests, three test layers (unit, integration against MinIO, end-to-end in
tmux), and a hermetic release build for Linux (four architectures), FreeBSD,
macOS and Windows.

The architecture is in good shape for adding features:

| Seam | What it gives a new feature |
|---|---|
| `ops.Operation` (`Describe` / `Run`) + `flows.Runner` | Confirmation, transfer queue, Background / Cancel, progress, failure ledger, Retry and Export — for free |
| Narrow ports in `internal/ops/ports.go` | An operation is unit-tested against a twelve-line fake, not a live endpoint |
| `session.Pane` | Location, listing and selection behind one mutex; no tview |
| `shell.Push` / `shell.Do` | Overlays that cannot destroy each other; UI updates that never block |
| `actionTable()` + `keymap.go` | A new action gets a name, a rebindable key, a palette entry and a generated help line |
| `internal/headless` | Any model-level capability can be exposed to scripts without the TUI |

So the valuable work is no longer "missing basics". It is in four places:
connectivity options the client cannot express, S3 capabilities it shows but
cannot change, limits that come from the listing widget and the single pinned
client, and the refactor backlog that makes all of the above cheaper.

## 2. Gaps found

Each row was checked in the code, not inferred from the docs.

| # | Gap | Evidence |
|---|---|---|
| G1 | HTTP proxies are ignored | `internal/model/model.go:431` builds an `http.Transport` with no `Proxy` field, so `HTTPS_PROXY` has no effect |
| G2 | No custom CA bundle; the only TLS choice is "verify" or "trust anything" | `InsecureSkipVerify: !cf.SSl` is the only TLS setting |
| G3 | Custom endpoints are always path-style | `HostnameImmutable: true` on every custom endpoint; no profile field for addressing style |
| G4 | No requester-pays, dual-stack or transfer acceleration | no `RequestPayer` / `UseDualstack` / `UseAccelerate` anywhere |
| G5 | AWS SDK is pinned to early-2023 releases | `go.mod`: `service/s3 v1.30.0`, `aws-sdk-go-v2 v1.17.3`; DESIGN.md already works around a `config v1.18.8` behaviour |
| G6 | Secrets are stored in plain text | `secret_key` / `session_token` in `config.json` (0600); no keyring or external-command option |
| G7 | The TUI filter cannot test size, age or class | `internal/match` is text / glob / regex only; headless `find` has `--larger` / `--smaller` / `--newer` / `--older` |
| G8 | Preview reads the head only | one ranged GET; no paging, no tail, no follow |
| G9 | No object ACLs | no `GetObjectAcl` / `PutObjectAcl`; only `CreateBucket` knows `public-read` |
| G10 | No per-object Object Lock | the dashboard reads the bucket's lock config; no retention or legal hold on objects |
| G11 | Bucket dashboard is mostly read-only | writes exist for policy, tags and versioning only; lifecycle and CORS cannot be edited |
| G12 | Uploads do not resume across runs | downloads do (`internal/model/resume.go`); uploads go through `s3manager.Uploader` and restart |
| G13 | Multipart objects cannot be verified | DESIGN.md *Known limitations*: "Verification cannot cover every object" |
| G14 | One client, pinned to the last bucket's region | DESIGN.md *Known limitations*: cross-region copy unsupported, `CreateBucket` uses the last bucket's region, the restore tracker reads *check failed* across regions |
| G15 | Listings cap at 20 000 rows per level | `listCap` in `internal/controller/listing.go`; the cause is `tview.List` |
| G16 | Rendering always targets the active pane | DESIGN.md *Known limitations* (inactive pane keeps its old column layout); REFACTOR.md *What is still open* |
| G17 | Every search and usage scan re-lists the bucket | no local index or snapshot |
| G18 | Headless commands are single-profile | DESIGN.md *Known limitations*; cross-profile copy exists only as `>` in the TUI |
| G19 | Six flows still open-code the Runner's pipeline | REFACTOR.md: `runCrossCopy`, `runBatchRename`, `runDelete`, `runUndo`, `runTrashRestore`, `runUndelete` |
| G20 | Read-only guard is 28 scattered `readOnlyBlocked` calls | REFACTOR.md; one forgotten call is a write on a read-only profile |
| G21 | No mouse support | no `EnableMouse` |
| G22 | No release automation or package-manager channels | CI builds to `/dev/null`; releases are `make release` by hand |
| G23 | Integration job does not run `-race` | REFACTOR.md *What is still open* |

## 3. Roadmap at a glance

Effort: **S** up to two days, **M** up to a week, **L** more than a week.

| Step | Feature | Closes | Effort | Depends on |
|---|---|---|---|---|
| 0.1 | AWS SDK upgrade | G5 | M | — |
| 0.2 | Connectivity options (proxy, CA, addressing, requester pays) | G1–G4 | M | 0.1 |
| 0.3 | Read-only enforced at the ports | G20 | S | — |
| 0.4 | Finish the `ops` conversion | G19 | M | — |
| 0.5 | CI hardening and release automation | G22, G23 | S | — |
| 1.1 | Attribute predicates in the query syntax | G7 | S | — |
| 1.2 | Secrets outside `config.json` | G6 | M | — |
| 1.3 | Shell completion and `profiles` command | — | S | — |
| 1.4 | Conditional create (`If-None-Match`) | — | S | 0.1 |
| 1.5 | Pager preview: page, tail, follow | G8 | M | — |
| 1.6 | Mouse support (opt-in) | G21 | S | — |
| 2.1 | Region-aware client pool | G14 | M | 0.1 |
| 2.2 | Object ACLs and public-exposure view | G9 | M | 0.3 |
| 2.3 | Object Lock: retention and legal hold | G10 | M | 0.3 |
| 2.4 | Lifecycle and CORS editors | G11 | M | 0.3 |
| 2.5 | Multipart-aware verification | G13 | M | — |
| 2.6 | Resumable uploads | G12 | L | 2.5 |
| 3.1 | Virtualized, pane-addressed listing | G15, G16 | L | — |
| 3.2 | Bucket catalog (local index, snapshots) | G17 | L | 1.1 |
| 3.3 | Cost and lifecycle insight | — | M | 3.2 (optional) |
| 3.4 | Cross-profile headless `cp` / `sync` | G18 | M | 0.4 |
| 3.5 | Persistent transfer queue | — | L | 0.4, 2.6 |
| 4.x | Tabs, client-side encryption, `serve` | — | L each | see tier |

Recommended order when one person works through it:
**0.3 → 0.1 → 0.2 → 1.1 → 1.2 → 0.4 → 2.1 → 2.2 → 2.3 → 2.4 → 1.5 → 2.5 → 2.6 → 3.1 → 3.2 → 3.4**,
with 0.5, 1.3, 1.4 and 1.6 slotted in as breathers. Tier 0 is ordered first
because 0.1 and 0.3 change what every later write feature is built on.

## 4. Rules every step follows

These come from how the repository already polices itself; a step is not done
until they hold.

1. **Layering.** Network I/O only in `internal/model`. No tview outside
   `internal/ui/*` and the controller's screen wiring. Long-running work is an
   `ops.Operation`, never a hand-rolled goroutine plus modal.
2. **Docs are tested.** `internal/controller/docs_test.go` fails the build when
   a new action is missing from CONFIGURING.md's hotkey and action-name
   tables, when a new profile field is missing from CONFIGURING.md or
   DESIGN.md, or when a doc names a file that does not exist. Update both docs
   in the same change.
3. **Guards.** Every mutating action honours read-only and, for deletes, safe
   delete. After step 0.3 this is structural; before it, add the
   `readOnlyBlocked` call.
4. **Compatibility is reported, not assumed.** An S3-compatible backend that
   lacks a call answers *not supported by this endpoint* (the classification in
   `internal/model/bucketconfig.go`), never a silent default.
5. **Tests at three levels.** Pure logic as unit tests; a model call as an
   integration test against MinIO (`-tags integration`); a user-visible flow as
   an e2e test (`e2e/`, tmux-driven).
6. **Clean tree.** `gofmt`, `go vet`, `staticcheck` and `go test -race ./...`
   pass (`make check`).
7. **Config is additive.** New profile fields are `omitempty` with a zero
   value that means "behave as before", so an old `config.json` needs no
   migration.

---

## Tier 0 — Foundations

Low user-visible surface, but each one removes a tax that later steps would
otherwise pay.

### 0.1 AWS SDK upgrade

**Why.** `service/s3 v1.30.0` predates conditional writes
(`PutObject` `IfNoneMatch`), the service-specific `BaseEndpoint` option, and
several fixes the project documents workarounds for. Steps 0.2, 1.4 and 2.1
need the newer API surface.

**Design.**

- Bump `aws-sdk-go-v2` and all `service/*`, `config`, `credentials`,
  `feature/s3/manager` modules together.
- Replace the global `aws.EndpointResolverWithOptionsFunc` in
  `model.GetConfig` (deprecated upstream) with per-client options:

  ```go
  // internal/model/client.go (new)
  func s3Options(cf Config) func(*s3.Options) {
      return func(o *s3.Options) {
          if cf.Url != "" && !isAWS(cf.Url) {
              o.BaseEndpoint = aws.String(cf.Url)
              o.UsePathStyle = cf.Addressing != AddressingVirtual // see 0.2
          }
          // Third-party stores often reject the trailer checksums newer SDKs
          // send by default; only send what the profile asked for.
          o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
          o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
      }
  }
  ```

- `explain.go` currently clears `cfg.EndpointResolverWithOptions` to reach real
  STS; with `BaseEndpoint` set on the S3 client only, that clearing goes away.
- Re-check the comment in `GetConfig` about a delegating profile falling back
  to IMDS: the behaviour belongs to the pinned `config v1.18.8` and may have
  changed.

**Risks — verify before starting.**

- Newer SDK releases compute a CRC32 request checksum by default and validate
  response checksums. MinIO handles this; older Ceph RGW and some hosted
  S3-compatible services do not. The two `WhenRequired` settings above are the
  mitigation; confirm the exact option names against the release being adopted.
- `checksum_algo` behaviour (`internal/model/write.go`, `checksum.go`) must be
  unchanged: the profile's explicit algorithm still wins.
- Presigned URLs must stay byte-compatible in shape (no surprise
  `x-amz-checksum-*` query parameters); `e2e/links_test.go` covers this.
- Minimum Go version may rise above 1.23; the cross-build matrix (riscv64,
  FreeBSD) must still pass.

**Tests.** The whole existing suite is the test. Add one integration test that
uploads with `checksum_algo` unset and asserts no checksum header was sent
(the headless suite's in-memory S3 fake can record request headers).

**Done when.** All three test layers pass on MinIO, and a manual smoke test
passes on one non-MinIO backend.

### 0.2 Connectivity options

**Why.** G1–G4: corporate networks (proxy, private CA), providers that require
virtual-hosted addressing, and requester-pays buckets are currently
unreachable, and `ignore_ssl` is the only way through a private CA.

**Profile fields** (all `omitempty`):

| Field | Values | Default | Effect |
|---|---|---|---|
| `proxy` | URL, or `"none"` | unset = environment | unset uses `http.ProxyFromEnvironment`; a URL forces it; `none` disables |
| `ca_bundle` | path to PEM | unset | appended to the system pool; `ignore_ssl` still wins |
| `addressing` | `auto` / `path` / `virtual` | `auto` | `auto` = today's behaviour (path-style for custom endpoints) |
| `request_payer` | bool | false | sends `x-amz-request-payer: requester` |
| `dualstack` | bool | false | AWS endpoints only |
| `accelerate` | bool | false | AWS endpoints only; ignored for bucket-level calls |

**Design.**

- `internal/config/config.go`: add the fields to `Config`.
  `internal/profile/profile.go` (`ModelConfig`) maps them onto `model.Config`;
  it is already the single place a stored profile becomes a connection.
- `internal/model/model.go`: extract transport construction.

  ```go
  func newTransport(cf Config) (*http.Transport, error) {
      t := &http.Transport{ /* existing dial / TLS / header timeouts */ }
      switch cf.Proxy {
      case "":     t.Proxy = http.ProxyFromEnvironment
      case "none": t.Proxy = nil
      default:
          u, err := url.Parse(cf.Proxy)
          if err != nil { return nil, fmt.Errorf("proxy: %w", err) }
          t.Proxy = http.ProxyURL(u)
      }
      pool, err := loadCABundle(cf.CABundle) // system pool + file
      // ...
      t.TLSClientConfig = &tls.Config{RootCAs: pool, InsecureSkipVerify: !cf.SSl}
      return t, nil
  }
  ```

- **Requester pays** is a field on roughly forty input structs. Do not set it
  call by call: add one smithy `Build` middleware in `s3Options` that sets the
  header when `cf.RequestPayer` is true. One place, impossible to forget.
- The cross-profile copy path builds a second model; it goes through
  `profile.ModelConfig` too, so it inherits all of this.
- UI: an "Advanced" section on the options form
  (`internal/controller/options.go`). Profile verify (`Ctrl+V`) reports the
  proxy in use and a CA-bundle parse error by name.
- Profile export (`internal/controller/export.go`): emit `ca_bundle` and
  addressing style for AWS CLI and rclone; state what `mc` cannot express, as
  it already does for session tokens.

**Behaviour change to call out in the release notes.** With `proxy` unset the
client starts honouring `HTTPS_PROXY` / `NO_PROXY`. That is what users expect,
but it changes the route for anyone who has those variables set today.

**Tests.** Unit: `newTransport` table test. Integration: an `httptest` proxy in
front of the in-memory S3 fake asserts requests arrive through it; a
self-signed server with its certificate as `ca_bundle` succeeds while one
without fails. Docs test covers the new fields automatically.

### 0.3 Read-only enforced at the ports

**Why.** G20. A read-only profile is a safety promise; today it holds because
28 call sites remember to check. Steps 2.2–2.4 add more writes.

**Design.**

- Split what the controller and ops need from the model into two interfaces,
  declared consumer-side as `ops/ports.go` already does:

  ```go
  // internal/model/guard.go (new)
  var ErrReadOnly = errors.New("profile is read-only")

  // Writer is every method that changes remote state.
  type Writer interface { /* Upload*, Delete*, Copy*, Move*, Put*, ... */ }

  // ReadOnly wraps a model so every Writer method returns ErrReadOnly
  // without touching the network.
  func ReadOnly(m *Model) *Guarded
  ```

  Implement `Guarded` by embedding `*Model` and overriding the writer methods.
  A reflection-based unit test enumerates `*Model`'s exported methods and
  fails when one is in neither an explicit `readers` nor `writers` list, so a
  new method cannot be added without classifying it.
- The controller stores the model behind an interface and wraps it at
  profile-open when `read_only` is set. Headless does the same in its runner.
- Keep the existing `readOnlyBlocked` calls: they produce the friendly
  up-front message. The wrapper is the backstop that makes a missing one a
  refused request rather than a write.
- Cross-profile copy's destination guard (`pickCrossDestination`) becomes the
  same wrapper on the destination model.

**Tests.** The classification test above; one integration test that calls
each writer method on a wrapped model and asserts `ErrReadOnly` with zero
requests sent.

### 0.4 Finish the `ops` conversion

**Why.** G19. The open-coded flows have the thinnest failure reporting (no
Retry or Export on cross-profile copy or undo), and steps 3.4 and 3.5 need
cross-profile copy to be a value that can run without the TUI.

**Design.** Two new operations, as REFACTOR.md already outlines.

1. `ops.PairMove` — a move over explicit source → destination pairs. Replaces
   `runUndo`, `runBatchRename` and `runTrashRestore`.

   ```go
   type Pair struct{ SrcBucket, SrcKey, DstBucket, DstKey string }

   type PairMove struct {
       Kind   Kind        // KindMove; label differs per caller
       Title  string
       Pairs  []Pair
       Mover  PairMover   // narrow port over model.MoveFilesEach
       Policy Overwrite   // Overwrite / SkipExisting, decided before Run
   }
   ```

   Because it reports exactly the keys it wrote, it also fixes the known
   limitation "a folder undo also moves pre-existing objects": undo replays
   the recorded pairs instead of reversing a whole destination folder.

2. `ops.CrossCopy` — GET from one endpoint, PUT to another.

   ```go
   type CrossCopy struct {
       Src     Opener        // existing port (archive.go)
       Dst     StreamPusher  // new port over model.UploadReader + tags/meta
       Items   []CrossItem
       Workers int
       Gate    Gate
   }
   ```

   `runCrossCopy` (264 lines) becomes a constructor. Retry re-runs the failed
   items only.

3. `runDelete` and `runUndelete` become `ops.Delete` over a `Deleter` port
   (`DeleteKeysEach`), with trash routing decided by the constructor.

Each conversion deletes its `opResult` usage; when the last one is gone,
`internal/controller/opresult.go` can go too.

**Tests.** Fake-store unit tests per operation, following
`internal/ops/copy_test.go`. Existing e2e tests (`writes_test.go`,
`panes_test.go`) must pass unchanged — that is the proof the conversion kept
behaviour.

### 0.5 CI hardening and release automation

**Design.**

- Add `-race` to the integration job (G23).
- A `release.yml` workflow on tag push: run `make release` in the existing
  builder image (`packaging/Dockerfile`), generate `SHA256SUMS`, attach
  everything to a GitHub release. No new build logic — the Makefile already
  does the work.
- Publish channels, in order of value: a Homebrew tap formula (macOS and
  Linux), an AUR `-bin` package, a Scoop manifest. Each is a small generated
  file updated by the release workflow.
- Embed version, commit and build date via `-ldflags -X`, and print them in
  `--version`.

Creating releases and pushing to a tap are outward-facing; the workflow
should run only on a manually pushed tag.

---

## Tier 1 — Quick wins

Each is self-contained and can ship in any order.

### 1.1 Attribute predicates in the query syntax

**Why.** G7. "Everything over 1 GiB", "older than 90 days", "still in
STANDARD" are the questions that precede a cleanup, and the filter, the
search, mark-by-pattern and sync excludes all share one syntax that cannot
ask them.

**Syntax.** Space-separated terms, ANDed. A term with a known prefix is a
predicate; anything else is the existing name query, unchanged.

| Term | Meaning |
|---|---|
| `size:>100M` `size:<1k` `size:10M..1G` | byte size; `k`/`M`/`G`/`T` are binary |
| `age:>90d` `age:<12h` | now − LastModified; `h`/`d`/`w`/`y` |
| `mod:>2026-01-01` `mod:2026-10` | absolute date, or a whole month/year |
| `class:GLACIER` `class:!STANDARD` | storage class, case-insensitive |
| `type:dir` `type:file` | folder or object |

`*.log size:>100M age:>30d` reads as it looks. A name that really starts with
`size:` is reachable as `re:^size:`.

**Design.**

- `internal/match`: keep `Matcher` as the name half; add

  ```go
  type Entry struct {
      Name  string
      Size  int64
      Mod   time.Time
      Class string
      IsDir bool
  }

  type Query struct {
      Name  Matcher
      Preds []Predicate   // each a func(Entry, now time.Time) bool + source text
  }

  func Parse(q string) (Query, error)
  func (q Query) Match(e Entry, now time.Time) bool
  ```

  `match.New` stays for callers that only have a name (sync excludes keep
  name-only semantics; a predicate there is a parse error, stated).
- Callers that switch to `Query`: the live filter (`session.Pane`'s filter),
  recursive search, mark / unmark by pattern (`marks.go`), headless `find`
  (its `--larger` family becomes sugar over the same predicates, one
  implementation).
- A half-typed predicate degrades the way a half-typed regex does today: the
  listing empties and the title names the reason.
- Folders have no size or date in a delimiter listing: `size:` and `age:` do
  not match folders; documented, and shown in the filter's hint line.

**Tests.** Table-driven parser and evaluator tests with a fixed `now`. Extend
`internal/controller/match_test.go` and `e2e/marks_test.go`.

### 1.2 Secrets outside `config.json`

**Why.** G6. Plain-text long-lived keys are the project's weakest security
property, and `aws_profile` only helps AWS users.

**Design.** Two mechanisms, cheapest first.

1. **`secret_cmd`** — a profile field holding a command whose stdout is the
   secret key (and optionally JSON with `access_key`, `secret_key`,
   `session_token`, `expires`, the `credential_process` shape).
   Works with `pass`, `op read`, `bw`, `gopass`, Vault, anything. No new
   dependency.

   ```go
   // internal/profile/secret.go (new)
   type cmdProvider struct{ argv []string; cache aws.Credentials }

   func (p *cmdProvider) Retrieve(ctx context.Context) (aws.Credentials, error)
   ```

   It is an `aws.CredentialsProvider`, wrapped in `aws.NewCredentialsCache`,
   so a JSON reply with `expires` is refreshed automatically — which also
   fixes the limitation "static session tokens expire, silently" for
   non-AWS stores. Run without a shell (`argv` split with the quoting rules
   `internal/usercmd` already implements), 30 s timeout, stderr surfaced in
   the error.

2. **`secret_store: "keyring"`** — the secret lives in the OS store under
   service `s3duck-tui`, account = profile name. Implement by shelling out to
   what the platform ships (`secret-tool` on Linux, `security` on macOS,
   PowerShell `CredRead` on Windows) behind one interface, so no cgo and no
   D-Bus library is linked into the static builds. Where no tool exists, the
   option is refused with the reason.

   ```go
   type Store interface {
       Get(profile string) (secret string, err error)
       Set(profile, secret string) error
       Delete(profile string) error
   }
   ```

- Profile form: a *Store secret in* selector (config file / keyring /
  command). Switching to keyring writes the secret to the store and blanks it
  in `config.json` in one step; clone and delete keep the store in sync.
- A `secret_cmd` runs a user-supplied command at profile-open. It is typed by
  the user into their own config, the same trust level as `commands.json`;
  say so in CONFIGURING.md.

**Tests.** `Store` fake for the form logic; `cmdProvider` against a tiny
script in a temp dir (plain and JSON replies, timeout, non-zero exit).

### 1.3 Shell completion and a `profiles` command

**Design.**

- `s3duck-tui profiles [--json]` lists profile names, endpoint, and flags
  (read-only, anonymous). Never prints keys.
- `s3duck-tui completion bash|zsh|fish` prints a completion script. The
  script completes subcommands and flags statically, profile names via
  `s3duck-tui profiles`, and `s3://` arguments via a hidden
  `s3duck-tui __complete -p PROFILE s3://bucket/pre` that lists one level with
  a 2 s timeout and prints nothing on error (completion must never hang or
  print to the terminal).
- Packaging installs the scripts to the standard locations (`.deb`, `.rpm`,
  FreeBSD pkg).

### 1.4 Conditional create

**Why.** Two flows promise "only ever creates" and enforce it with a
check-then-write that can race: *New object from `$EDITOR`* and headless
`cp -n`. `If-None-Match: *` makes the server enforce it.

**Design.** Depends on 0.1.

- `model.WriteOptions` gains `CreateOnly bool`; `UploadReader` / `UploadFile`
  set `IfNoneMatch: aws.String("*")` when it is on.
- A `412 PreconditionFailed` maps to a typed `model.ErrExists`.
- Backends that do not implement the header ignore it or answer
  `501 NotImplemented`. On `NotImplemented`, fall back to today's HEAD check
  and remember the answer per endpoint for the session. The existing
  pre-check stays in all cases, because it gives the error *before* the editor
  opens.
- Multipart uploads: the condition applies on `CompleteMultipartUpload`;
  **verify** that the adopted SDK's upload manager forwards it, otherwise
  limit `CreateOnly` to single-request uploads and keep the HEAD check above
  the part size.

### 1.5 Pager preview: page, tail, follow

**Why.** G8. The preview answers "what does this start with"; the questions
people have about logs are "what does it end with" and "what is it doing
now".

**UX.** Inside `P`: `PgDn` / `PgUp` page through the object, `G` jumps to the
end, `g` to the start, `/` searches the loaded window, `F` follows. The title
shows the byte range on screen and the object size.

**Design.**

- `internal/model/content.go`: `ReadRange(ctx, bucket, key, off, n, ifMatch)`
  — a ranged GET pinned to the ETag seen at open, so pages of two versions
  are never mixed (the pattern download resume already uses).
- `internal/controller/pager.go` (new), pure logic first:

  ```go
  type pager struct {
      size   int64
      etag   string
      window int64                 // bytes per fetch, 256 KiB
      cache  map[int64][]byte      // offset → chunk, LRU of 16
  }
  func (p *pager) lines(top int64, rows int) (text []string, next int64)
  ```

  Line boundaries are found inside the fetched window; a line longer than the
  window is shown truncated with a marker rather than fetched whole.
- **Tail** is one suffix-range GET (`bytes=-N`).
- **Follow** polls HEAD every 2 s (configurable); when the size grew and the
  object is append-only in practice (same key, larger size), fetch
  `bytes=old-`. S3 objects are replaced, not appended, so a changed ETag with
  a smaller size restarts from the tail and says so. Follow stops on `Esc`
  and when the overlay closes; it uses the listing's cancellable-context
  pattern.
- Compressed objects (`.gz`, `.zst`) cannot be range-read mid-stream: paging
  is sequential-only for them (forward, from a streaming decoder), and tail
  is refused with the reason.
- The formatted views (JSON, CSV, log columns) apply per window where the
  format is line-oriented (CSV, JSONL, logs) and to the head only for whole-
  document JSON.
- Headless: `s3duck-tui cat --tail N` and `--follow`.

**Tests.** `pager` unit tests against an in-memory byte source (line splits at
chunk borders, multi-byte UTF-8 at chunk borders, huge lines). Integration
test for `ReadRange` `If-Match` behaviour when the object is replaced.

### 1.6 Mouse support (opt-in)

**Design.** `--mouse` / `S3DUCK_MOUSE=1` / a `mouse` key in a new
`settings.json` calls `app.EnableMouse(true)`. Click selects, double-click
opens, wheel scrolls, click on the other pane focuses it, click on a column
header sorts. Off by default because it takes over the terminal's own text
selection — which matters for copying a key name or a presigned link.

---

## Tier 2 — S3 capability gaps

### 2.1 Region-aware client pool

**Why.** G14 is the root of three documented limitations: cross-region copy,
`CreateBucket` landing in the last-visited bucket's region, and the restore
tracker failing across regions. All three come from one mutable client that
`RefreshClient` re-points on every bucket entry.

**Design.**

```go
// internal/model/clients.go (new)
type clientPool struct {
    mu      sync.Mutex
    base    aws.Config
    byRegion map[string]*s3.Client
    regionOf map[string]string        // bucket → region (the existing cache)
}

func (p *clientPool) forBucket(ctx context.Context, bucket string) (*s3.Client, error)
func (p *clientPool) forRegion(region string) *s3.Client
```

- Every model method that takes a bucket resolves its client through
  `forBucket` instead of reading `m.client`. `RefreshClient` shrinks to
  warming the cache; the "old client stays on failure" rule becomes "the
  cache entry is not written on failure".
- Custom endpoints have one region: the pool degenerates to a single client
  and no extra requests are made. The request-economy tests
  (`regioncache_test.go`, `e2e/scale_test.go`) pin that.
- **Cross-region copy:** `CopyObject` is sent to the *destination* region's
  client with the source named in `CopySource`; S3 handles the cross-region
  read. `UploadPartCopy` likewise. No client-side streaming is needed.
- **`CreateBucket`** takes an explicit region: the profile's, shown in the
  create form as an editable field.
- **Restore tracker** uses `forBucket`, so *check failed* across regions goes
  away.
- Uploader and downloader managers are created per client and cached beside
  it.

**Risk.** This touches most of `model.go` (2 082 lines). Do it mechanically in
two commits: first route every call through an accessor that still returns
the single client; then swap the accessor's body for the pool.

**Tests.** Unit: pool resolution with a fake region lookup, concurrent
`forBucket` under `-race`. Integration against MinIO proves no regression;
true cross-region behaviour needs a manual AWS check, listed in the PR.

### 2.2 Object ACLs and public-exposure view

**Why.** G9. "Is this object public, and how do I stop that?" is a daily
question on any bucket that serves files, and the client can currently answer
neither half.

**UX.**

- The details panel gains an *Access* line: `private`, `public-read`,
  `custom (3 grants)`, `ACLs disabled (bucket owner enforced)`, or
  `not supported by this endpoint`. Fetched lazily with the existing HEAD, not
  per listing row.
- New action `object.acl` (suggested: leader + `A`): a dialog listing the
  grants, with **Make private**, **Make public-read** and, for several marked
  items or a folder, the same as a bulk job.
- The plain object URL is offered next to the presigned link when the object
  is public.

**Design.**

- `internal/model/acl.go`: `GetObjectACL`, `PutObjectCannedACL`, returning the
  dashboard's four-state classification (set / unset / unsupported / denied).
  `AccessControlListNotSupported` maps to the *ACLs disabled* state with the
  explanation that access is governed by the bucket policy.
- Bulk changes reuse `ops.Batch` with a new edit kind — one confirmation, the
  queue, Retry and Export, no new UI.
- Only canned ACLs are written. Arbitrary grant editing is rarely wanted and
  easy to get wrong; the dialog displays custom grants read-only.
- **Exposure scan** (palette: *Find public objects*): walks the prefix with a
  bounded worker pool calling `GetObjectAcl`, lists the objects granting
  `AllUsers` or `AuthenticatedUsers`. It costs one request per object, so the
  confirmation states the count first, and the scan is cancellable. It also
  reads the bucket policy and public-access block once and states plainly
  when those, not ACLs, are what makes the bucket public — an ACL scan that
  reports "nothing public" on a bucket with a public policy would mislead.

**Tests.** MinIO does not implement object ACLs faithfully; unit-test the
classification against recorded error shapes in the headless suite's
in-memory fake, and mark the live path as manually verified on AWS.

### 2.3 Object Lock: retention and legal hold

**Why.** G10. On a locked bucket, deletes and purges fail with an
`AccessDenied` the client cannot currently explain, and compliance users
cannot see or set what protects an object.

**UX.**

- Version browser (`v`) rows show `locked until 2027-03-01 (COMPLIANCE)` or
  `legal hold`.
- New action `object.lock` (suggested: leader + `l`): show retention mode,
  retain-until date and legal hold; set or extend retention; toggle legal
  hold. Applies to the selected version.
- Purge (`, X`) pre-checks a sample and warns "N versions are under retention
  and will be refused" before it starts, rather than producing N failures.

**Design.**

- `internal/model/lock.go`: `GetObjectLock(ctx, bucket, key, versionID)`
  (retention + legal hold in parallel), `PutObjectRetention`,
  `PutObjectLegalHold`.
- **Rules encoded in the UI, not left to the server's error:**
  - COMPLIANCE retention can only be extended; the form disables shortening.
  - GOVERNANCE can be shortened or removed only with
    `BypassGovernanceRetention`; that is a separate, explicitly labelled
    checkbox, off by default, never remembered.
  - Setting retention is not undoable in COMPLIANCE mode. The confirmation
    says so in those words and requires typing the retain-until date.
- `explain.go` learns the Object Lock denial shape, so a refused delete names
  the retention instead of suggesting a policy problem.
- Bulk set through `ops.Batch`, same as 2.2.

**Tests.** MinIO supports Object Lock: integration tests on a bucket created
with lock enabled (set, extend, refuse-shorten, legal hold blocks a version
delete). e2e for the form's guard rails.

### 2.4 Lifecycle and CORS editors

**Why.** G11. The dashboard shows lifecycle and CORS but changing either
means leaving for another tool; policy, tags and versioning are already
writable, so the pattern exists.

**UX.** On the dashboard (`, b`), `e` on the Lifecycle or CORS section opens
the current configuration as JSON in `$EDITOR`. On save: validate, show a
unified diff of old against new (the differ in `preview.go` already exists),
confirm, write. `d` deletes the configuration, with confirmation.

**Design.**

- `internal/model/bucketconfig.go`: `PutLifecycle`, `DeleteLifecycle`,
  `PutCORS`, `DeleteCORS`. JSON uses the AWS CLI's field names
  (`aws s3api put-bucket-lifecycle-configuration` input), so documents are
  portable both ways; a small explicit mapping to the SDK types, not
  reflection.
- **Validation before the request** (pure, unit-tested):
  each rule has an ID and a filter; transition days increase along the class
  chain; expiration is after the last transition; no two rules with the same
  ID. Lifecycle mistakes delete data on a schedule, so the confirmation also
  summarises effect in plain words: "objects under `logs/` are **deleted**
  after 30 days".
- A failed save keeps the edited text in a temp file the error names, as
  `edit.go` does.
- Starter templates when nothing is configured: *expire after N days*,
  *abort incomplete multipart uploads after 7 days* (pairs with `, m`),
  *transition to IA then Glacier*; a permissive and a strict CORS rule.

**Tests.** Validator unit tests; integration round-trip on MinIO (which
supports lifecycle; CORS support is **verify**, and reported as unsupported
where absent); e2e using a scripted `$EDITOR`, as `e2e/writes_test.go` does.

### 2.5 Multipart-aware verification

**Why.** G13. Every upload above the part size is multipart, so today the
largest and most valuable objects are exactly the ones `V` and
`verify_downloads` cannot check.

**Design.** A multipart ETag is `md5(concat(md5(part_i))) + "-" + N`. It can
be recomputed locally if the part boundaries are known.

- Discover part sizes, cheapest first:
  1. `GetObjectAttributes` with `ObjectParts` (exact sizes; AWS).
  2. `HEAD ?partNumber=1` → the first part's `Content-Length`; assume uniform
     parts with a shorter last one, and check `N` matches.
  3. Infer: try the common sizes (5, 8, 16, 32, 64 MiB and this client's own
     growth rule from `newUploader`) for which `ceil(size / part) == N`.
- `internal/model/checksum.go`: `compositeMD5(r io.Reader, partSizes []int64)`
  streams the file once, hashing each part and the running list of digests.
- The same applies to composite `CRC32` / `CRC32C` / `SHA*` checksums-of-
  checksums when the object carries one.
- `VerifyResult` gains a `Method` ("whole-object sha256", "multipart etag,
  16 MiB parts", "size only") so a pass states what was actually compared.
- SSE-KMS and SSE-C objects have non-MD5 ETags: still reported as not
  verifiable by ETag, as today.
- Candidate (3) can produce a false "mismatch" if the guess is wrong, so a
  mismatch under inferred parts is reported as *could not verify (part layout
  unknown)*, never as corruption. Only (1) and (2) may report a mismatch.

**Tests.** Unit tests with fixed part layouts and known ETags; an integration
test that uploads above the part size to MinIO and verifies the download.

### 2.6 Resumable uploads

**Why.** G12. A 40 GiB upload that dies at 90% restarts from zero and leaves
an incomplete multipart upload costing storage until `, m` is run.

**Design.** Replace `s3manager.Uploader` for large files with an own
multipart driver; keep the manager for small ones.

- **State record.** A download keeps its record beside the target file; an
  upload has no such place, so its record goes in the state directory:
  `$XDG_STATE_HOME/s3duck-tui/uploads/<hash>.json`, where the hash covers
  profile, bucket, key and absolute local path.

  ```go
  type uploadState struct {
      Bucket, Key, UploadID string
      LocalPath   string
      Size        int64
      ModTime     time.Time   // of the local file when the upload began
      PartSize    int64
      Write       WriteOptions // SSE, checksum algo, content type
      Started     time.Time
  }
  ```

- **Resume protocol.** On upload start: if a record exists and the local
  file's size and mtime match, call `ListParts`; for each part the server
  holds, compare its ETag with the local part's MD5 (or its checksum, when a
  checksum algorithm is on) and skip matching ones; upload the rest;
  `CompleteMultipartUpload`. Any mismatch in file identity → abort the old
  upload ID and start clean. The server's part list is the truth; the record
  only stores what the server cannot tell us.
- **Driver.**

  ```go
  // internal/model/mpu.go (new)
  func (m *Model) uploadMultipart(ctx context.Context, f *os.File, st *uploadState,
      progress func(written, total int64)) error
  ```

  A worker pool over part numbers, each part an `io.SectionReader` (seekable,
  so the SDK's retryer can resend it), throttled through the existing
  bandwidth limiter, with the profile's checksum algorithm per part. Part
  size follows the existing 10 000-part growth rule.
- **Cancel vs. abort.** Today a cancelled upload aborts the multipart upload
  (`uploadabort_test.go` pins this). New rule: uploads of 64 MiB or more are
  *kept* on cancel, failure or quit; smaller ones abort as now. The transfers
  panel shows a kept upload as *paused — resumes on next upload*, and
  `, m` lists it with its origin so it can be aborted deliberately.
- **Hygiene.** Records older than 7 days are dropped at start-up and their
  upload IDs aborted on the next open of that profile; S3 itself drops parts
  after the bucket's abort-incomplete lifecycle rule, and a `NoSuchUpload` on
  resume is handled as "start clean".
- Stream uploads (`UploadReader`: stdin, cross-profile copy, editor saves)
  are not seekable and do not resume; unchanged.
- Step 2.5's composite hashing verifies the result after completion.

**Tests.** Unit: resume planning as a pure function
`plan(local parts, server parts) → to upload`. Integration on MinIO: kill
mid-upload via context, resume, assert only missing parts were sent (count
`UploadPart` calls) and the final object's bytes match. Race test on the
worker pool.

---

## Tier 3 — Scale and insight

### 3.1 Virtualized, pane-addressed listing

**Why.** G15 and G16, and the REFACTOR.md item "`ui/screens` holds one
screen". `tview.List` stores a formatted item per row, which is why
`listCap` exists; and `renderList` always targets the active pane, which is
why the inactive pane's columns go stale.

**Design.** A custom primitive that draws only the visible rows, reading from
the pane's data.

```go
// internal/ui/widgets/listing.go (new)
type RowSource interface {
    Len() int
    Row(i int, width int) (cells []Cell, marked bool) // formatted on demand
}

type Listing struct {
    *tview.Box
    src      RowSource
    top, cur int
    // SetSource, SetCurrent, Current, SetChangedFunc, SetSelectedFunc
}

func (l *Listing) Draw(screen tcell.Screen) // formats rows [top, top+height)
```

- `session.Pane` already holds the objects, filter, sort and selection; a thin
  adapter in the controller implements `RowSource` over a pane's *view* (the
  filtered, sorted index slice). Formatting a row moves from "build 20 000
  strings on every render" to "format the 50 on screen".
- Each pane owns a `Listing`, so rendering is addressed to a pane by
  construction. `renderList(pane)` replaces `renderList()`; the inactive-pane
  limitation disappears, and so does the re-fetch `swapAndFocus` does to
  self-heal.
- Sort and filter operate on an index slice (`[]int32`), not on formatted
  rows. A filter keystroke over a million entries is a scan of names — a few
  tens of milliseconds — and can be made incremental (a narrower query
  filters the previous result).
- Raise `listCap` to a memory bound instead of a render bound: about 150
  bytes per object as stored today, so 1 000 000 rows ≈ 150 MiB. Make the cap
  a setting, default 200 000, and keep the *partial* marker.
- The profiles screen gets its own widget instance instead of sharing the
  browser's list (what `c.browsing` distinguishes today).

**Migration.** Introduce `Listing` behind the existing render function for
the browser only; port the profiles screen second; other `tview.List` users
(versions, duplicates, usage, deleted) are bounded and stay as they are.

**Risk.** The largest UI change in the roadmap. Every e2e test asserts on
rendered rows, which makes the suite a strong safety net; expect pixel-level
differences (scroll position after refresh, highlight style) to need
deliberate decisions.

**Tests.** `Listing.Draw` on a `tcell.SimulationScreen` (the theme tests
already use one): scroll bounds, resize, wide runes, marked rows.
`e2e/scale_test.go` extended to 200 000 keys with a render-time assertion.

### 3.2 Bucket catalog: local index and snapshots

**Why.** G17. Search, usage, duplicates and compare each walk the bucket
again; on a bucket of ten million keys that is 10 000 LIST requests and
minutes per question. A local snapshot makes repeat questions instant and
adds one the client cannot answer at all today: *what changed since last
week?*

**UX.**

- Palette: *Catalog: snapshot this bucket / prefix*. Runs as a background
  job with the usual progress.
- With a snapshot present, `Ctrl+F` offers *Search snapshot (taken 2h ago)*
  — instant — beside the live search. The usage browser and duplicate finder
  get the same choice. Results always state the snapshot's age.
- *Catalog: compare snapshots* shows added / removed / changed keys and the
  size delta between two snapshots.
- Headless: `catalog snapshot`, `catalog find` (the 1.1 predicates),
  `catalog diff`, for cron.

**Design.**

- New package `internal/catalog`, no tview, no network (it is fed by a
  lister port).
- **Storage: sorted, chunked, compressed flat files** rather than an embedded
  database. Listings arrive in key order already; zstd is already a
  dependency (`klauspost/compress`); and a pure-Go SQLite would add several
  megabytes to binaries built for a RISC-V board.

  ```
  $XDG_STATE_HOME/s3duck-tui/catalog/<profile>/<bucket>/<timestamp>/
      manifest.json      # prefix, started, finished, counts, bytes, complete
      keys-00000.zst     # ~64k records each: key, size, mtime, etag, class
      index.json         # first key of each chunk → chunk file
  ```

  Prefix lookups binary-search `index.json`; a full scan (name search,
  predicates) streams chunks in parallel. Two snapshots diff with one merge
  pass, in constant memory.
- Fed by `ListObjectsStream` with no delimiter, sharded across top-level
  prefixes by a worker pool where the bucket has them.
- **Import S3 Inventory**: a manifest-driven reader for the CSV format that
  S3 Inventory writes, producing the same snapshot layout — the way to
  catalogue a billion-object bucket without listing it. (ORC and Parquet
  inventories are out of scope.)
- `manifest.complete = false` for a cancelled or failed snapshot; incomplete
  snapshots are never offered for diff and are labelled in search.
- Retention: keep the newest N per bucket (default 5), configurable.
- **Privacy:** a catalog is a full list of key names on disk. Files are
  `0600`, the feature is explicit (never automatic), and CONFIGURING.md says
  where it lives and how to delete it — the same stance as the activity log.

**Tests.** Pure package: writer/reader round trip, prefix seek, diff merge,
truncated-chunk handling. Property test: snapshot of a generated key set
equals the set. Integration: snapshot a MinIO bucket and compare with a live
listing.

### 3.3 Cost and lifecycle insight

**Why.** The usage browser already knows bytes per prefix per storage class.
Two more columns turn "how big" into "what does it cost and what should
move".

**Design.**

- **Cost column.** `~/.config/s3duck-tui/prices.json`: price per GiB-month
  per storage class, per profile or endpoint. Ships with *no* built-in
  prices — they vary by region, date and provider, and a wrong built-in
  number is worse than none. A commented example is in CONFIGURING.md. With
  the file present, the usage browser shows an estimated monthly storage cost
  per node, labelled as an estimate from the user's own table, excluding
  requests, retrieval and transfer.
- **Age histogram.** One more aggregate per usage node: bytes by age bucket
  (< 30 d, 30–90 d, 90 d–1 y, > 1 y), from `LastModified`, which the walk
  already has.
- **Lifecycle preview.** Given the bucket's lifecycle rules (already read by
  the dashboard) and a usage walk or a 3.2 snapshot, a pure function reports
  what each rule matches now: objects and bytes that would transition or
  expire. This makes 2.4's editor safe: preview an edited configuration
  against real data before saving it.

  ```go
  // internal/catalog/lifecycle.go
  func Simulate(rules []Rule, objs iter.Seq[Object], now time.Time) []RuleEffect
  ```

  Scope: prefix and tag-free filters, size filters, days- and date-based
  expiration and transition for current versions. Tag filters need a request
  per object and are reported as "not evaluated", not guessed.

### 3.4 Cross-profile headless `cp` and `sync`

**Why.** G18. Provider migration is the classic scripted job, and it is
exactly what the headless commands cannot do.

**Design.** Depends on 0.4 (`ops.CrossCopy`).

- Address syntax: a profile-qualified URI, `PROFILE:s3://bucket/key`, valid
  wherever an `s3://` URI is. `-p` stays the default for unqualified URIs.

  ```
  s3duck-tui cp -r minio:s3://data/ aws:s3://backup/data/
  s3duck-tui sync old:s3://b/ new:s3://b/ --delete --checksum
  ```

  `internal/cli.ParseS3URI` gains the optional prefix; profile names may not
  contain `:` (validated at profile creation — **verify** no existing
  restriction conflicts).
- `headless` opens a model per distinct profile and picks the operation:
  same profile → server-side copy (today's path); different → `ops.CrossCopy`.
- `syncer`: remote → remote planning is endpoint-agnostic already (it diffs
  two `SyncEntry` lists); `ApplyOp` gets a cross-endpoint create/update that
  streams through `CrossCopy`'s item path. ETag comparison across providers is
  only meaningful for single-part plain-MD5 ETags; `--checksum` across
  profiles compares those and falls back to size + mtime otherwise, stated in
  the plan.
- Guards are per side: the destination profile's read-only flag is what
  blocks; the source may be read-only.
- TUI: the sync form's remote → remote direction accepts the other pane when
  it is on a different profile (`, o`).

### 3.5 Persistent transfer queue

**Why.** Quitting cancels everything; a queued overnight batch does not
survive a closed laptop lid or an SSH drop.

**Design.** Depends on 0.4 (all operations are values) and 2.6 (uploads can
resume; downloads already can).

- Each operation gains a serialisable spec:

  ```go
  type Spec struct {
      Kind    Kind
      Profile string            // resolved again at restore
      Payload json.RawMessage   // per-kind: targets, destination, policy
  }
  type Specced interface { Operation; Spec() Spec }
  func Restore(s Spec, deps Deps) (Operation, error)
  ```

  Overwrite answers already given are stored in the payload, so a restored
  job never asks again.
- `jobs.Queue` writes `queue.json` in the state directory on every state
  change (add, finish, cancel), atomically (temp file + rename).
- On start-up, unfinished jobs appear in the transfers panel as *interrupted*
  and are resumed only on an explicit keypress — never automatically: the
  credentials, the network and the user's intent may all have changed.
- Not persisted: jobs whose source is a stream (stdin, editor), and archive
  downloads (documented as non-resumable).
- A lock file prevents two instances from both adopting the queue.

---

## Tier 4 — Stretch

Larger bets. Each needs a short design review of its own before starting;
listed here so the earlier tiers do not paint them into a corner.

### 4.1 Tabs / workspaces

More than two locations at once: `panes [2]*session.Pane` becomes a list of
workspaces, each holding its own pair. Cheap after 3.1 (rendering is already
pane-addressed) and expensive before it. Session restore saves the tab set.

### 4.2 Client-side encryption

Encrypt on upload, decrypt on download, with [age](https://age-encryption.org)
recipients configured per profile; the object carries a metadata marker so
the client knows to decrypt. Consequences to design for: sizes and ETags no
longer match the plaintext (sync must compare via stored plaintext metadata),
server-side copy still works, range reads need age's chunked format, and a
lost key is lost data — which the UI must say when the option is turned on.

### 4.3 `serve`: a local read-only gateway

`s3duck-tui serve -p prod s3://bucket/prefix/ --listen 127.0.0.1:8080`
exposes a prefix over plain HTTP (and optionally WebDAV) using the profile's
credentials, so tools that cannot speak S3 or handle SSO can read it. Bound
to loopback by default, read-only, honours the bandwidth throttle. This turns
local credentials into an unauthenticated local endpoint, so the bind address
and a generated access token need care.

---

## 5. Considered and not proposed

| Idea | Why not |
|---|---|
| S3 Select in the preview | AWS has closed it to new customers; few compatible stores implement it |
| FUSE mount | cgo and a kernel dependency against a deliberately static, multi-platform build; `rclone mount` exists |
| Embedded SQLite for the catalog | binary size and build complexity on the small targets (RISC-V, armv7); flat sorted files fit the access pattern |
| Built-in price tables | stale or wrong prices presented as fact; the user-supplied table in 3.3 is honest about its source |
| Arbitrary ACL grant editing | rarely needed, easy to misconfigure; canned ACLs cover the real cases (2.2) |
| Automatic resume of the queue at start-up | acts on stale intent with possibly changed credentials; explicit keypress instead (3.5) |
| Plugin system | `commands.json` already covers "open with"; a real plugin ABI is a maintenance commitment out of proportion to demand |
