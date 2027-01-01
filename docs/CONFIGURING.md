S3Duck-TUI — Configuring
======

Detailed configuration reference. For a quick start see [README.md](../README.md); for internals see [DESIGN.md](DESIGN.md).

## Command line

```
s3duck-tui [flags] [s3://bucket[/prefix/ | /key]]

  -p, --profile NAME   open this profile straight away
  -c, --config FILE    use FILE instead of ~/.config/s3duck-tui/config.json
      --notify MODE    auto | off | command | osc9 | osc777 (also S3DUCK_NOTIFY)
      --theme NAME     default | terminal | light | solarized-dark | gruvbox
                       (also S3DUCK_THEME; otherwise theme.json)
      --mouse          click, double-click and wheel in the browser
                       (also S3DUCK_MOUSE=1, or "mouse" in settings.json)
  -v, --version        print the version and exit
  -h, --help           print this help and exit
```

Flags may come before or after the location, and `--` ends them. A location
opens in place of the profile's remembered one, once; `Ctrl+P` and reopening
the profile behave as usual. It needs `--profile` unless only one profile is
configured. A mistyped profile, a missing `--config` file or an unknown flag
is reported on stderr with exit status 2 before the TUI starts. `--config`
chooses a profile list only: `keys.json`, the activity log and the restore
tracker stay where they always are.

### Headless commands

```
s3duck-tui ls      [-r] [--json] [s3://bucket[/prefix]]
s3duck-tui cat     [--tail N|SIZE] [-f] [--interval 2s] s3://bucket/key
s3duck-tui cp      [-r] [-n] SRC DST
s3duck-tui mv      [-r] [-n] s3://SRC s3://DST
s3duck-tui rm      [-r] [--permanent] s3://bucket/key
s3duck-tui presign [--expires 1h] [--put] [--qr] s3://bucket/key
s3duck-tui stat    [--json] s3://bucket/key
s3duck-tui du      [-H] [-d N] [--json] s3://bucket[/prefix]
s3duck-tui find    [--name PAT] [--larger SIZE] [--smaller SIZE]
                   [--newer WHEN] [--older WHEN] [--where QUERY]
                   [--json] s3://bucket[/prefix]
s3duck-tui sync    [--delete] [--checksum] [--exclude PAT] [--two-way]
                   [--conflicts POLICY] [--dry-run] [--permanent] SRC DST
s3duck-tui sync    --job NAME [--dry-run] [--permanent]
s3duck-tui sync    --jobs
s3duck-tui profiles   [--json]
s3duck-tui completion bash|zsh|fish

  each also takes -p/--profile, -c/--config, -q/--quiet and -h/--help
```

The command comes first; its flags may come before or after the operands.
The profile is chosen as for the TUI (`--profile`, or the only one there
is), and everything it says applies: credentials, the throughput cap,
Content-Type detection, encryption and checksums on writes, and the
read-only flag, which refuses `cp` to S3 (local → S3 and S3 → S3), `mv`,
`rm`, `presign --put`, and any `sync` that writes to S3 (S3 → local is allowed).

- `ls` without a location lists buckets; with one it lists that folder
  (`PRE name/` for folders, then date, size and name), or the object itself
  when the key is one; `-r` lists every key under the prefix. A location
  that holds nothing fails (exit 1, `nothing at …`), so a script can test for
  a key; an empty bucket or an empty folder does not.
- `cat` writes an object to stdout (`cp s3://… -` does the same), and
  `cp - s3://bucket/key` uploads stdin, of any length, to that key. `--tail`
  prints only the last N lines, or with a unit (`64k`, `1M`) the last N bytes,
  and reads no more of the object than it needs. `-f` keeps running and prints
  what is added, looking every `--interval` (2 s by default). S3 objects are
  replaced, not appended to: a new version that does not continue the old one
  has its end printed after a note on stderr.
- `cp` copies local → S3 (`-r` for a directory; symlinks are not followed,
  and each one skipped is named on stderr),
  S3 → local (`-r` for a prefix) and S3 → S3 (server-side, same profile). A
  destination ending in `/`, or an existing directory, keeps the source's
  name. Downloads go through a temp file renamed into place when complete, and
  a key whose name would leave the target directory (`../x`) is refused.
  Destinations are replaced unless `-n` (a recursive `-n` lists the
  destination once rather than asking about every key). A write under `-n` is
  also conditional on the server (`If-None-Match`) where the endpoint supports
  it, so an object that appears in between is kept. A recursive copy
  moves `transfer_workers` objects at a time (default 4, or 8 for small ones), keeps empty
  directories as folder markers (and recreates them on the way back), and
  reports a failure and carries on; the exit status says it failed.
- `rm` deletes one object, or with `-r` everything under a folder (one
  listing, then DeleteObjects in batches of a thousand); never a
  whole bucket. On a safe-delete profile it refuses without `--permanent`,
  since the trash is the TUI's and nothing here moves into it.
- `presign` prints a GET link (or, `--put`, an upload link), 1 hour by
  default and at most `7d`; `--qr` also draws it as a QR code.
- `mv` moves within S3 (same profile): one object, or with `-r` everything
  under a prefix. Each key is copied, then its source deleted; `-n` leaves
  existing destinations (and their sources) alone. A bucket root, or an
  object onto itself, is refused.
- `stat` prints an object's HEAD — size, modification time, ETag, storage
  class, Content-Type and the other headers, encryption, restore status,
  user metadata — and its tags.
- `du` totals a prefix: folders down to `-d` levels (default 1), the total,
  and a breakdown by storage class when there is more than one; `-H` prints
  sizes as `1.5 MiB`.
- `find` lists every key under a prefix that passes all the given tests:
  `--name` (text, `*`/`?` glob or `re:` regex, as in the TUI's filter,
  against the relative key or the base name), `--larger` / `--smaller`
  (`10M`, `1.5GiB`; k/m/g/t are binary) and `--newer` / `--older` (a date,
  an RFC 3339 time, or an age such as `7d` or `12h`). `--where` takes the
  browser's whole [query syntax](#filter-and-search-queries), e.g.
  `--where 'size:>1G age:>90d *.log'`.
- `sync` makes DST match SRC with the TUI's own engine: local → S3,
  S3 → local or S3 → S3 (server-side), or `--two-way` between a directory
  and a prefix (either order), which shares its history with the TUI's
  two-way runs of the same pair. The plan goes to stderr and is applied at
  once; `--dry-run` prints it on stdout and changes nothing. `--delete`
  removes what the source lacks (only after every copy succeeded; on a
  two-way run it propagates deletions), and on a safe-delete profile a sync
  that deletes on S3 (anything but S3 → local) also needs `--permanent`,
  since sync's deletions bypass the trash. `--exclude`
  takes the filter's syntax and may be repeated; `--conflicts` is `leave`
  (default), `newer`, `local` or `remote`. `--job NAME` runs a job saved from
  the TUI's sync form with its own settings; `--jobs` lists them (name,
  direction, what they sync; tab-separated). A two-way run that left
  conflicts alone still exits 0; they are listed with `!` in the plan.
- `profiles` lists the configured profiles, tab-separated: name, endpoint and
  flags. Keys are never printed.
- `completion` prints a completion script for commands, flags, profile names
  and `s3://` locations. The packages install it; otherwise load it with
  `source <(s3duck-tui completion bash)` (or `zsh`), or
  `s3duck-tui completion fish | source`.
- `--json` on `ls`, `find` and `profiles` writes one JSON object per line (key, size,
  modification time, ETag, storage class); on `stat` and `du`, one document.

Results go to stdout and progress lines to stderr (`-q` silences them). An
S3 failure is reported by what it means (`s3://b/k: no such object`, `no such
bucket`, `access denied (needs s3:GetObject; …)`), not as the SDK's request-ID line.
Names printed to a terminal — keys in `ls`, `find`, `du`, `stat` and the
progress lines — show control characters escaped (`\x1b`, `\n`), so a key
holding an escape sequence cannot rewrite the screen; output to a pipe or a
file, and `--json`, carry the exact key.
Exit status 0 is success, 1 a failure, 2 a usage mistake; Ctrl+C cancels and
exits 130 (`interrupted`).

### Notifications

A finished background job and a Glacier restore becoming readable ring the
bell and post a notification, chosen with `--notify` or `S3DUCK_NOTIFY`:

- `auto` (default) — `notify-send` on Linux/BSD when a display is available
  (`DISPLAY` / `WAYLAND_DISPLAY`), `osascript` on macOS; otherwise nothing
  beyond the bell, which is what an SSH session gets;
- `command` — the same programs, without the display check;
- `osc9` / `osc777` — an escape sequence the terminal turns into a
  notification (iTerm2, WezTerm, kitty, foot, Ghostty, Windows Terminal…),
  which also works over SSH. Inside tmux it is wrapped for passthrough, which
  needs `set -g allow-passthrough on` (tmux 3.3+). Opt-in, because a terminal
  that does not understand it shows nothing at best;
- `off`.

Object names are stripped of control characters before they reach a
notification, so a key cannot smuggle escape sequences to the terminal. The
first failed notification command (`notify-send` / `osascript`) is noted in
the activity log, as is `command` mode finding no such program.

## Configuration

Profiles live in `~/.config/s3duck-tui/config.json` as a JSON array of:

```json
{
  "name":         "minio-local",
  "base_url":     "https://s3.example.com",
  "region":       "us-east-1",
  "access_key":   "AKIA...",
  "secret_key":   "...",
  "session_token": "",
  "ignore_ssl":   false,
  "download_dir": "~/Downloads/s3",
  "max_bytes_per_sec": 0,
  "bookmarks": [{"name": "photos/2024/", "bucket": "photos", "prefix": "2024/"}]
}
```

`region` is optional for non-AWS endpoints, and is what requests are signed with until a bucket is entered. Entering a bucket, on any endpoint, asks `GetBucketLocation` for that bucket's region (once per bucket while the profile is open; the answer is cached) and sends what concerns that bucket to its region (for an `amazonaws.com` URL, on the SDK's regional endpoint rather than `base_url`). The profile's own region stays as it is, and is where new buckets are created unless the form names another. If the lookup fails, requests keep using the profile's region and an error toast says so — on a backend without `GetBucketLocation`, at every bucket entry. `download_dir` is optional: without it `Ctrl+D` asks with a directory picker each time (an open local pane takes precedence either way), while verify (`V`, which looks for the local copy there), version downloads, Export list and the sync form's default use `~/Downloads`, and a new local pane opens there if it exists. A leading `~` is expanded to the user's home directory. `max_bytes_per_sec` (0 = unlimited) caps combined upload/download throughput. `bookmarks` are managed in-app (Ctrl+B), and `sync_jobs` from the sync form (see *Saved sync jobs*); all three are omitted from the file when unset. `session_token` is only needed for static temporary credentials and is easiest to obtain via **Ctrl+I → import from `~/.aws`** on the profiles screen; it is omitted when empty. Note that `secret_key` and `session_token` are stored in plaintext (the file is `0600`; the mode is re-applied at every start, so a hand-made file is tightened too). A `null` entry in the list is ignored.

### Per-profile options (`o` on the profiles screen)

Behaviour settings live on a second form, because the connection form is
already as tall as a small terminal can show. The last two fields below are
not on it: they are recorded automatically.

```json
{
  "aws_profile":       "sso-dev",
  "secret_store":      "keyring",
  "secret_cmd":        "",
  "proxy":             "http://proxy.corp:3128",
  "ca_bundle":         "~/certs/corp-ca.pem",
  "addressing":        "path",
  "request_payer":     false,
  "dualstack":         false,
  "accelerate":        false,
  "anonymous":         false,
  "public_buckets":    ["noaa-ghcn-pds", "sentinel-cogs"],
  "read_only":         true,
  "trash":             true,
  "trash_prefix":      ".s3duck-trash/",
  "no_mime_detect":    false,
  "sse":               "aws:kms",
  "sse_kms_key_id":    "arn:aws:kms:...",
  "checksum_algo":     "CRC32C",
  "verify_downloads":  true,
  "transfer_workers":  8,
  "last_bucket":       "reports",
  "last_prefix":       "2026/"
}
```

- **`aws_profile`** delegates credentials to the AWS SDK's own resolution for
  that `~/.aws` profile instead of the static keys. This is what makes SSO,
  assume-role and `credential_process` profiles usable — and what keeps them
  refreshed. Nothing is stored here but the profile's name.
- **`anonymous`** sends every request unsigned, for public buckets: the keys
  and `aws_profile` are ignored (setting both is refused on the form). S3 has
  no anonymous bucket listing, so **`public_buckets`** is the list shown on
  the bucket screen — comma-separated on the form; with none, the bucket
  screen says so and `g` (`s3://bucket/`) reaches any public bucket. The
  profile export writes `--no-sign-request` / an empty-key `mc` alias / a
  keyless rclone remote.
- **`read_only`** refuses every write for this profile (delete, upload, copy,
  move, rename, paste, undo, metadata, storage class, version restore/delete,
  purge, undelete, bulk edits, upload links, bucket versioning and tags, sync to
  remote, trash operations). Browsing, searching and downloading still
  work, and the header shows `[READ-ONLY]` in red. The S3 client itself
  refuses writes as well, so nothing the app does can change the bucket.
- **`trash`** turns delete — the browser's and the duplicate finder's — into a
  server-side move under `trash_prefix` (default `.s3duck-trash/`), inside a
  timestamped folder that preserves the original key. `R` restores, asking
  first if the original key is occupied again. Deleting a whole bucket, a
  version or something already in the trash, and emptying the trash, delete
  for real; a sync drops the trash prefix from both sides, so its
  delete-extraneous pass (real deletes too) never reaches it.
- **`no_mime_detect`** switches off Content-Type derivation on upload, for
  buckets whose types are managed elsewhere.
- **`sse`** / **`sse_kms_key_id`** encrypt what this app writes (`AES256` or
  `aws:kms`): uploads, edits, folder markers, cross-profile copies (with the
  destination profile's setting) and every server-side copy, single-request or
  multipart. Without them a copy gets the destination bucket's default, except
  a same-bucket copy whose source headers were read first (a single object, a
  metadata or storage-class rewrite, a version restore, anything above 5 GiB),
  which keeps the source's encryption; copies up to 5 GiB sized from a folder
  listing or a sync plan skip that read and get the bucket default.
- **`checksum_algo`** asks S3 to verify an additional checksum on uploads,
  edits, folder markers, cross-profile copies and single-request copies — not
  on multipart copies above 5 GiB, because `UploadPartCopy` cannot send one.
- **`verify_downloads`** re-reads each downloaded file and compares it against
  the object's whole-object checksum or, failing that, its ETag when that is a
  plain MD5 (single-part, not SSE-KMS). A multipart object's checksum-of-parts
  and an SSE-KMS object's ETag are reported as not verifiable rather than as a
  mismatch.
- **`transfer_workers`** is how many objects one upload, download or sync moves
  at a time, from 1 to 16 on the form (a larger value written into
  `config.json` by hand is not capped). Omitted (or blank on the form) it is 4,
  or 8 when the objects average 1 MiB or less. It widens
  each job, not the queue — at most two jobs still move bytes at once — and
  `max_bytes_per_sec` still caps them all together. Past a dozen or so a single
  endpoint tends to answer with throttling rather than throughput.
- **`last_bucket`** / **`last_prefix`** are saved when you leave the profile
  with `Ctrl+P` and when you quit with `Ctrl+Q` — not on every navigation, and
  not on `Ctrl+C`, which exits without saving — so the profile reopens where it
  was left (on the bucket list they are cleared; with the local pane active the
  previous location is kept). The save re-reads `config.json` and rewrites
  only these two fields of that one profile, so it neither clobbers what
  another running instance saved nor writes over a config that failed to load.

### Connection and secret key (`o`, then *Connection…*)

- **`proxy`** — a proxy URL (`http://`, `https://` or `socks5://`), or `none`
  to connect directly. Left empty, `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`
  are honoured, as other tools do. **Before this option existed they were
  ignored**: with them set, requests now take the proxy; `none` restores the
  old route.
- **`ca_bundle`** — a PEM file trusted in addition to the system's CAs, for an
  endpoint behind a private one. `ignore_ssl` still wins over it.
- **`addressing`** — `path` (`host/bucket/key`) or `virtual`
  (`bucket.host/key`). Left out (*auto* on the form): path-style on a custom
  endpoint, virtual-hosted on AWS. Some providers accept only `virtual`.
- **`request_payer`** — send `x-amz-request-payer: requester` with every
  request, accepting the charges a requester-pays bucket passes on.
- **`dualstack`**, **`accelerate`** — AWS's IPv6 endpoints and transfer
  acceleration. Refused on any other endpoint. Only object uploads and
  downloads are accelerated, and the bucket must have acceleration enabled.

`Ctrl+V` names the proxy a check went through, and a CA bundle that cannot be
read is reported by its path.

The secret key can live outside `config.json`. *Secret key kept in* moves it:

- **OS keyring** (`"secret_store": "keyring"`) — filed under service
  `s3duck-tui`, account = the profile's name, and removed from the config file.
  Linux and the BSDs need `secret-tool` (libsecret) and an unlocked keyring;
  macOS and Windows use what they ship. Copying, renaming and deleting the
  profile keep the entry in step. Two config files (`--config`) with a profile
  of the same name share one entry.
- **command** (`secret_cmd`) — a command that prints the secret key on its first
  line: `pass show s3/prod`, `op read "op://Work/s3/secret"`. It may instead
  print JSON with `access_key`, `secret_key`, `session_token` and `expires` (or
  the fields an AWS `credential_process` prints); then it is run again shortly
  before `expires`, so temporary credentials keep working on any store. It
  runs without a shell (quotes group words; nothing is expanded), must finish
  within 30 seconds, and cannot prompt in the terminal. Like `commands.json`,
  it is a program you chose to run: treat a config file from somebody else
  accordingly.
- **config file** — `secret_key`, in plain text, as before.

The key is stored in, or fetched from, its new place before the config file is
changed, so a keyring that refuses or a command that fails leaves the profile
as it was. A session token stays in the config file, unless a command supplies
one.

### Keymap (`~/.config/s3duck-tui/keys.json`)

Every browser-screen action has a name (see *Action names* below); the file
rebinds any of them. A missing file means the defaults, a malformed one is
reported at startup and ignored, and a binding that cannot be used leaves that
action's default in place.

```json
{
  "leader": ",",
  "keys": {
    "preview": "z",
    "usage": "Ctrl+J",
    "delete": ""
  },
  "leader_keys": {
    "activity-log": "L"
  }
}
```

`keys` sets an action's direct chord and `leader_keys` its chord behind the
leader; setting either drops that action's default in the same namespace, so a
rebind never leaves the old key working too. `usage` and `verify` ship with one
of each, and any action may be given either.

A chord is one character or one key name, optionally with modifiers. `Alt+`
combines with anything. `Ctrl+` works only with a letter (`Ctrl+J`,
`Ctrl+Alt+J`). `Shift+<letter>` is that letter's upper case (`Shift+s` is `S`)
and is refused on anything else — write the shifted character itself (`>`,
not `Shift+.`). The key names are `Enter`, `Esc`/`Escape`, `Tab`, `Backtab`,
`Backspace`, `Del`/`Delete`, `Insert`, `Home`, `End`, `PgUp`, `PgDn`,
`Up`/`Down`/`Left`/`Right` and `F1`–`F12`, plus `Space` for the space
character; only `Alt+` combines with a key name (`Alt+Left`), and `Ctrl+` or
`Shift+` on one is refused with a warning. Modifiers and key names are
case-insensitive. An empty chord unbinds the action. Binding a chord another
action already holds takes it over, with a startup warning, and the other
action loses that key. The leader key (default `,`, changed with `"leader"`)
prefixes the second namespace, and pressing it shows what it offers in the
header.

#### Action names

The names `keys.json` accepts, with their default chords (the hotkey panel
shows chords and descriptions, not these names). The `-alt` actions are second
keys for the same command, so each can be rebound or unbound on its own.

| Action | Default key | Does |
| --- | --- | --- |
| `up` | `Backspace` | Go up one level (`..`) |
| `toggle-select` | `Space` | Mark / unmark the highlighted item |
| `select-all` | `Ctrl+S` | Mark everything visible |
| `clear-selection` | `Ctrl+X` | Clear the marks |
| `mark-pattern` | `+` | Mark the visible items matching a pattern |
| `unmark-pattern` | `-` | Unmark the visible items matching a pattern |
| `invert-marks` | `*` | Invert the marks on the visible items |
| `filter` | `/` | Filter the listing live |
| `cancel-listing` | `Esc` | Stop a running listing (otherwise Esc passes through) |
| `refresh` | `r` | Re-list from the server |
| `refresh-alt` | `F5` | Re-list from the server |
| `sort-key` | `s` | Cycle the sort key: name / size / date |
| `sort-dir` | `S` | Reverse the sort |
| `download` | `Ctrl+D` | Download |
| `upload` | `Ctrl+U` | Upload through the local file browser |
| `delete` | `Delete` | Delete (into the trash on a safe-delete profile) |
| `create` | `Ctrl+N` | New bucket / folder |
| `rename` | `Ctrl+R` | Rename; pattern rename when several are marked |
| `copy` | `Ctrl+Y` | Copy to a bucket + prefix; uploads from a local pane, downloads into one |
| `move` | `Ctrl+T` | Move to a bucket + prefix |
| `yank` | `y` | Copy to the object clipboard |
| `cut` | `x` | Cut to the object clipboard |
| `paste` | `p` | Paste the object clipboard here |
| `undo` | `u` | Undo the last move / rename |
| `search` | `Ctrl+F` | Recursive search |
| `properties` | `Ctrl+L` | Object properties |
| `presign` | `Ctrl+W` | Presigned share link |
| `goto` | `g` | Go to a path or `s3://` URI |
| `summary` | `Ctrl+G` | Size summary |
| `usage` | `G`, leader `u` | Usage browser |
| `preview` | `P` | Preview (ranged GET) |
| `verify` | `V`, leader `v` | Verify the local copy against the object |
| `versions` | `v` | Version history |
| `metadata` | `m` | Metadata and tags |
| `storage-class` | `c` | Storage class / Glacier restore |
| `edit` | `e` | Edit in `$EDITOR` |
| `new-object` | `n` | New object, written in `$EDITOR` |
| `duplicates` | `D` | Find duplicates |
| `sync` | `Ctrl+E` | Sync |
| `compare-panes` | `=` | Compare the two panes |
| `cross-profile-copy` | `>` | Copy to another profile |
| `bookmarks` | `Ctrl+B` | Bookmarks |
| `palette` | `Ctrl+K` | Command palette |
| `transfers` | `t` | Transfers panel |
| `history-back` | `[` | History back |
| `history-forward` | `]` | History forward |
| `history-back-alt` | `Alt+Left` | History back |
| `history-forward-alt` | `Alt+Right` | History forward |
| `dual-pane` | `Ctrl+O` | Toggle dual pane |
| `swap-pane` | `Tab` | Switch pane (dual-pane) |
| `local-pane` | `l` | Point the other pane at a local directory, or back |
| `profiles` | `Ctrl+P` | Back to profiles |
| `hotkeys` | `Ctrl+H` | Hotkeys panel |
| `about` | `Ctrl+A` | About |
| `quit` | `Ctrl+Q` | Quit (`Ctrl+Q` itself always quits, see *Hotkeys*) |
| `trash-restore` | `R` | Restore the marked items from the trash |
| `trash-empty` | leader `t` | Empty the trash |
| `activity-log` | leader `a` | Activity log |
| `bucket-config` | leader `b` | Bucket dashboard |
| `abort-uploads` | leader `m` | Abort incomplete multipart uploads |
| `diff-local` | leader `d` | Diff the object against its local copy |
| `download-archive` | leader `z` | Download as one .tar.gz / .zip |
| `restores` | leader `r` | Glacier restore tracker |
| `copy-uri` | leader `c` | Copy the `s3://` URI of the marked / highlighted items |
| `presign-upload` | leader `p` | Presigned upload link (PUT) |
| `purge` | leader `X` | Purge versions of the marked / highlighted items (permanent) |
| `deleted-objects` | leader `D` | Deleted objects under this folder (undelete) |
| `other-pane-profile` | leader `o` | Open a profile in the other pane |
| `export-listing` | leader `e` | Export this listing as CSV / JSON |
| `theme` | leader `T` | Theme: preview and switch, `s` saves the choice |
| `commands` | leader `!` | Your commands (`commands.json`) |
| `sync-jobs` | leader `j` | Saved sync jobs |
| `object-acl` | leader `A` | Object access: show the ACL, make private or public |
| `object-lock` | leader `l` | Object Lock: retention and legal hold |

### Settings (`~/.config/s3duck-tui/settings.json`)

The app's own preferences, all optional:

```json
{"mouse": true, "follow_seconds": 5}
```

- `mouse` (off by default) turns the mouse on: a click moves the cursor, a
  double click opens, the wheel scrolls, a click on a column header sorts by
  it, and a click in the other pane switches to it. The terminal then selects
  text only with Shift held. `--mouse` and `S3DUCK_MOUSE=1` do the same for
  one run.
- `follow_seconds` (2 by default, at least 0.5) is how often the preview looks
  for new text while it follows an object with `F`.

A broken file is reported at startup, and the defaults apply.

### Themes (`~/.config/s3duck-tui/theme.json`)

`--theme NAME` or `S3DUCK_THEME` picks a built-in for the run and ignores the
file. Otherwise the file, when there is one, names the base and adjusts it:

```json
{"theme":"gruvbox","colors":{"blue":"#3c6e71","gray":"silver"}}
```

The built-ins are `default` (the terminal's own palette — no change at all),
`terminal` (as `default`, but the terminal's background shows through),
`light`, `solarized-dark` and `gruvbox`. The app draws with the sixteen named
colours, and a theme is a mapping from those names — `black`, `maroon`,
`green`, `olive`, `navy`, `purple`, `teal`, `silver`, `gray`, `red`, `lime`,
`yellow`, `blue`, `fuchsia`, `aqua`, `white`, plus `darkred` — to `#rrggbb`,
another colour name, or `default`. What each name is used for: `black` is the
background, `white` the text, `gray` muted text, `blue` the selection and
dialog background (with `white` text on it), `lime` the success dialog, `red`
errors (text and dialog), `aqua` the profile name in the header and `green`
labels. Colours drawn as RGB (pictures, QR codes) are not names and are never
changed. Anything in the file that cannot be used is reported at startup and
the rest still applies; an unknown `--theme` is a usage error (exit status 2).

### Custom commands (`~/.config/s3duck-tui/commands.json`)

```json
{"commands": [
  {"name": "Open in VS Code", "run": "code --wait {local}", "key": "O"},
  {"name": "Line count",      "run": "aws s3 cp {uri} - | wc -l", "mode": "output", "credentials": true},
  {"name": "Copy as curl",    "run": "echo curl -O {url} | xclip -sel c", "leader_key": "u", "mode": "background"}
]}
```

Placeholders, each shell-quoted when substituted: `{uri}`, `{bucket}`,
`{key}`, `{name}`, `{url}` (a presigned GET link, 1 hour), `{local}` (the
object downloaded to a temp file first; in a local pane, the file itself),
the plural `{uris}`, `{keys}`, `{names}`, `{urls}`, `{locals}` for every
marked item, and `{prefix}`, `{profile}`, `{endpoint}`, `{region}`. The same
values are in the environment as `S3DUCK_URI`, `S3DUCK_KEY`, … (plural ones
one per line). `mode` is `terminal` (default: the TUI is suspended while it
runs, then waits for Enter unless `"wait": false`), `background`, or
`output` (shown in a dialog, up to 1 MiB). `"credentials": true` exports the
profile's credentials as `AWS_*` variables (keys and session token,
`AWS_PROFILE` for a profile that delegates to `~/.aws`, or
`AWS_NO_SIGN_REQUEST` for an anonymous one), plus
`AWS_ENDPOINT_URL` / `AWS_ENDPOINT_URL_S3` for a non-AWS endpoint and
`AWS_REGION` / `AWS_DEFAULT_REGION` when a region is set — off by default. `key` / `leader_key` bind it; a key taken from a built-in
action is a startup warning, and the command wins. Every command is also in
the palette (`Run: …`) and on `, !`. Temp downloads are removed on exit.

### Saved sync jobs (`sync_jobs` in a profile)

The sync form's **Save job…** stores what it holds — direction, local
directory, bucket and prefix, delete, checksum, excludes, conflict policy —
under a name in the open profile. `, j` lists them (Enter previews, Del
removes), the palette has a *Sync job: NAME* entry for each, and
`s3duck-tui sync -p PROFILE --job NAME` runs one from a script. In
`config.json`:

```json
"sync_jobs": [
  {"name": "site", "direction": "upload", "local": "~/site", "bucket": "www", "prefix": "", "delete": true, "exclude": [".git"]},
  {"name": "dr", "direction": "remote", "bucket": "data", "prefix": "", "dst_bucket": "data-dr", "dst_prefix": "mirror/", "checksum": true},
  {"name": "notes", "direction": "two-way", "local": "~/notes", "bucket": "me", "prefix": "notes/", "conflicts": "newer"}
]
```

`"direction"` is `"upload"`, `"download"`, `"remote"` or `"two-way"`.
`"bucket"` / `"prefix"` are the remote side (the source of a download or a
remote copy, otherwise the destination); `"dst_bucket"` / `"dst_prefix"` are
a remote copy's destination. A job is checked like the form when it runs: a
bad exclude pattern or an overlapping remote copy is refused before anything
is listed.

### Two-way sync

*local ⇄ remote* in the sync form keeps a record of both sides after each
run (`$XDG_STATE_HOME/s3duck-tui/sync/`, one file per profile, directory and
prefix). The next run compares each side with that record: a path changed
on one side is copied to the other, one deleted on one side is deleted on
the other when *delete extraneous* is on (otherwise the copy that is left
is restored), and one changed on both is a conflict, settled by *On conflict*
— leave and list them (default), newer wins, local wins, remote wins. The
first run has no record: paths on one side only are copied, equal ones are
recorded, different ones are conflicts, and nothing is deleted. The record
only moves forward for paths that ended in agreement, so a failed or
cancelled run is safe to repeat.

### Activity log

Operations are appended to `$XDG_STATE_HOME/s3duck-tui/activity.log` (default
`~/.local/state/s3duck-tui/activity.log`, mode `0600`, rotated once at 2 MiB)
as `timestamp<TAB>profile<TAB>message`. Multi-item deletes, copies, moves,
batch renames and syncs write one line of counts rather than one per key, and
keymap warnings are recorded here too. The in-app view (`, a` or palette →
*Activity log*) still shows the current session only.

## Hotkeys

`Ctrl+H` opens the in-app list of these. It scrolls (↑/↓, PgUp/PgDn, Home/End,
`j`/`k`) and sizes itself to the terminal, so the tail of the list is reachable
on a short one; `Esc`, `Enter`, `Tab`, `q` or `Ctrl+H` closes it.

**Profiles screen**

| Key | Action |
| --- | --- |
| ↑ / ↓ | Navigate |
| Enter | Open profile |
| Ctrl+N | Create profile |
| Ctrl+I | Import a profile from `~/.aws/credentials` / `~/.aws/config` (terminals send Ctrl+I as Tab, so Tab here does the same) |
| Ctrl+E | Edit profile (connection) |
| o | Per-profile options (credentials source incl. anonymous, read-only, trash, SSE, checksums, parallel transfers) |
| x | Export the profile for the AWS CLI / mc / rclone (secrets left out) |
| Ctrl+Y | Copy / clone profile |
| Ctrl+V | Verify profile (test connection) |
| Del | Delete profile |
| Ctrl+H | Hotkeys help |
| Ctrl+A | About |
| Ctrl+Q | Quit (asks first while transfers run, and cleans them up) |

**Browser screen**

| Key | Action |
| --- | --- |
| ↑ / ↓ | Navigate |
| Enter | Open folder / bucket |
| Backspace | Go up (`..`) |
| / | Filter the current listing live — text, `*.glob`, `re:regex` and conditions such as `size:>1G` (Enter keeps it, Esc clears); see [Filter and search queries](#filter-and-search-queries) |
| Esc | Stop a running listing (what has arrived stays browsable) |
| s / S | Sort: cycle name → size → date / reverse the direction |
| r / F5 | Refresh the current listing |
| Ctrl+F | Recursive search under the current prefix; Enter reveals a hit, `x` exports the hits |
| Ctrl+O | Toggle dual-pane (Midnight Commander style) |
| Tab | Switch active pane (dual-pane) |
| Ctrl+B | Bookmarks — go to / add current / remove |
| Ctrl+K | Command palette (incl. abort incomplete uploads, bucket config, activity log) |
| [ / ] | History back / forward (also Alt+← / Alt+→) |
| y / x / p | Clipboard: copy / cut / paste objects |
| u | Undo last move/rename |
| t | Transfers panel (background download/upload jobs) |
| Ctrl+P | Back to profiles |
| Ctrl+N | Create bucket / folder |
| Ctrl+D | Download current item or all selected (parallel; `transfer_workers` wide) |
| Ctrl+U | Open local FS browser to upload |
| Ctrl+E | Sync: local ⇄ this prefix, or this prefix → another bucket/prefix (dry-run plan first) |
| = | Compare the two panes (dual-pane, read-only; each through its own profile) |
| D | Find duplicates under this prefix (size + ETag); Enter reveals, d deletes a copy |
| e | Edit the highlighted object in `$EDITOR` (small text objects) |
| n | New object: name a key, write it in `$EDITOR`, upload it (never replaces) |
| > | Copy marked objects/folders to a bucket in another profile (streams cross-endpoint) |
| Ctrl+G | Bucket / folder size summary |
| Space | Toggle selection on item |
| Ctrl+S | Select all visible |
| Ctrl+X | Unselect all |
| + / - | Mark / unmark the visible items matching a query (text, `*.glob`, `re:regex`, `size:>1G` …) |
| * | Invert the marks on the visible items |
| Ctrl+R | Rename highlighted object, or batch/pattern rename when >1 marked |
| Ctrl+Y | Copy selected / marked objects to a destination bucket + prefix (cross-bucket) |
| Ctrl+T | Move selected / marked objects to a destination bucket + prefix (cross-bucket) |
| Ctrl+L | Object properties (name, size, modified, ETag, link) |
| v | Version history — restore / download / lock (`l`) / permanently delete a version; with several marked, purge their versions |
| m | Edit object metadata and tags (with several marked, or a folder: a bulk edit of all of them) |
| c | Change storage class, or request a Glacier restore (bulk, like `m`) |
| Ctrl+W | Copy presigned (time-limited) share link to clipboard (an anonymous profile copies the plain URL); the result offers it as a QR code |
| g | Go to a path or `s3://bucket/key` (starts with the current location) |
| Del / Delete | Delete marked objects, or the highlighted one (recursive for prefixes; into the trash on safe-delete profiles) |
| l | Point the other pane at a local directory (`Ctrl+Y` uploads from it) |
| P | Preview the highlighted object (ranged GET; gzip/zstd decoded, JSON indented, CSV/TSV as columns, tar listed, hexdump for binaries); see [Preview keys](#preview-keys). Images are drawn; `f` shows one at full resolution where the terminal has a graphics protocol |
| G | Usage browser — drill down by size, with a storage-class breakdown; `x` exports a level |
| V | Verify the local copy against the object's checksum |
| R | Restore the marked items from the trash (safe-delete profiles) |
| , | Leader key — press it, then one of the keys it lists in the header |
| Ctrl+H | Hotkeys help (generated from your keymap) |
| Ctrl+A | About |
| Ctrl+Q | Quit (asks first while transfers run, and cleans them up) |

**Leader namespace** — press `,` (the leader), then one of:

| Key | Action |
| --- | --- |
| , a | Activity log |
| , b | Bucket dashboard (versioning, encryption, object lock, public access block, tags, lifecycle, replication, CORS, website, notifications, logging, policy; `t` edits tags, `v` enables / suspends versioning, `e` edits and `d` deletes the [lifecycle or CORS rules](#lifecycle-and-cors-rules)) |
| , c | Copy the `s3://` URI of the marked items, the highlighted one, or the current folder |
| , d | Diff the highlighted object against its local copy (`n` / `N` jump between changes) |
| , m | Incomplete multipart uploads: abort them, and see which are paused uploads of yours |
| , A | Object access: who can read the object; make it private or public (bulk with several marked) |
| , l | Object Lock: retention and legal hold of the object (bulk with several marked) |
| , p | Presigned upload link (PUT) for a key here |
| , X | Purge versions of the marked / highlighted items: every version, or old versions only (permanent) |
| , D | Deleted objects under this folder: Space marks, `u` undeletes, `v` opens the history |
| , o | Open a profile in the other pane (dual panes on two accounts) |
| , e | Export this listing — what the filter shows, in the order shown — as CSV or JSON |
| , T | Theme — the highlighted one is previewed live; Enter keeps it for this run, `s` saves it to `theme.json`, Esc reverts |
| , ! | Your commands from `commands.json` (see *Custom commands*) |
| , j | Saved sync jobs — Enter previews one (then Apply), Del removes it; save one with the sync form's *Save job…* |
| , t | Empty the trash (safe-delete profiles) |
| , u | Usage browser (same as `G`) |
| , v | Verify the local copy (same as `V`) |
| , r | Glacier restore tracker (Enter reveals, `r` checks now, Del forgets, `c` clears finished) |
| , z | Download the marked items, or the highlighted one, as one .tar.gz / .zip |

Pressing the leader lists its namespace in the header, so it needs no memorising.

The browser-screen and leader bindings above are defaults: each belongs to a
named action (see *Action names* under *Configuration*) that
`~/.config/s3duck-tui/keys.json` can rebind, and `Ctrl+H` shows the list as it
is actually bound. The rest is fixed: the profiles screen's keys, and the list
widget's own ↑/↓, Enter, PgUp/PgDn and Home/End. `Ctrl+Q` is caught before the
keymap on both screens, so it always quits: rebinding `quit` adds a key rather
than moving it, unbinding it removes nothing, and binding `Ctrl+Q` to another
action has no effect.

### Preview keys

The preview (`P`) reads an object a page at a time, so a file of any size can
be walked from either end.

- `PgDn` / `PgUp`, the arrows and `j` / `k` scroll; at the end of what is
  loaded, the next or previous page is read.
- `g` or `Home` goes to the start of the object, `G` or `End` to its end.
- `/` searches the page on screen; `n` / `N` are the next and previous hit.
- `F` follows: text added to the object is shown as it arrives, until `Esc`.
- `r` switches between raw and formatted, `e` edits in `$EDITOR`, `Esc` closes.

### Filter and search queries

The filter (`/`), mark by pattern (`+` / `-`), recursive search (`Ctrl+F`) and
`find --where` read the same query: a name pattern, any number of conditions,
or both. Everything given has to match.

The name pattern is text (a substring), a glob with `*` and `?`, or a regular
expression after `re:`. Case does not matter.

| Condition | Examples | Matches |
| --- | --- | --- |
| `size:` | `size:>1G`, `size:<=10k`, `size:1M..5M`, `size:0` | Size; k, M, G and T are powers of 1024 |
| `age:` | `age:>90d`, `age:<12h`, `age:1w..4w` | Time since it was modified (m, h, d, w, y) |
| `mod:` | `mod:2026-10`, `mod:>=2026-01-15`, `mod:2026-01..2026-03` | Modification date; a month or year is the whole of it |
| `class:` | `class:GLACIER`, `class:!STANDARD` | Storage class |
| `type:` | `type:file`, `type:dir` | Files or folders |

`size:>100M age:>90d *.log` is every `.log` over 100 MiB that has not changed
in 90 days. Terms are separated by spaces, so a condition has none inside it.
A listing knows no size, date or class for a folder, so those conditions hide
folders. A condition that cannot be read matches nothing, and the pane title
says so. To search for a name that looks like a condition, use a regular
expression: `re:^size:`. A sync's exclude patterns are names only.

### Object access

`, A` shows an object's ACL, and what the bucket adds to it: whether its policy
is public, and what the public access block and object ownership allow. It
offers *Make private*, *Make public-read* (both ask first, and replace every
other grant) and, for a public object, *Copy URL*. With several objects marked
it changes all of them. The details panel shows the ACL of the object the
cursor rests on.

*Find public objects* in the command palette reads the ACL of every object under
the current folder, one request each, and lists the public ones; `p` there
makes them all private. An empty result says nothing about a public bucket
policy, so the result always states that too.

### Object Lock

In a bucket created with Object Lock, `, l` (or `l` in the version history)
sets what keeps a version from being deleted:

- **GOVERNANCE** retention until a date. A caller with the right permission can
  shorten or lift it by ticking *Bypass governance*, which is never remembered.
- **COMPLIANCE** retention until a date. Nobody can shorten or lift it, the
  root account included, so it takes typing the date to confirm.
- A **legal hold**, which has no date and stays until it is released.

Retention lasts through the end of the date given, in UTC. The version history
marks protected versions, and a purge says beforehand if some will be refused
(it looks at up to 200 of them).

### Lifecycle and CORS rules

`e` in the bucket dashboard (`, b`) opens the lifecycle or CORS rules in
`$EDITOR`, as the JSON the AWS CLI uses. A bucket without rules offers a few
to start from. Before anything is sent the rules are checked, then shown as a
diff with what they mean in words: which objects get deleted, and when. `y`
saves them. A save is refused if the rules changed in the meantime, and the
text of one that failed is kept in a file the message names. `d` deletes them.

### Interrupted uploads

An upload of 64 MiB or more that is cancelled, fails, or is cut off by quitting
keeps the parts it sent. Uploading the same file to the same key again sends
only the rest, as long as the file has not changed. The server bills for the parts
until then: `, m` lists such uploads as paused and can abort them, and one
older than a week is aborted when its profile is next opened. A record of each
is kept in `$XDG_STATE_HOME/s3duck-tui/uploads/` (default
`~/.local/state/s3duck-tui/uploads/`).
