package headless

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nexusriot/s3duck-tui/internal/cli"
	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/profile"
)

// completeCommand is the hidden command the completion scripts call for
// s3:// arguments.
const completeCommand = "__complete"

const (
	// completeTimeout bounds one completion, credentials included: a Tab that
	// takes longer is worse than one that offers nothing.
	completeTimeout = 2 * time.Second
	// completeMax is how many candidates are worth offering.
	completeMax = 1000
)

// flagDoc describes a flag to the completion scripts. arg is what its value
// is: "" (none), "profile", "file", "text", or the choices separated by "|".
type flagDoc struct{ short, long, arg, help string }

var commonFlags = []flagDoc{
	{"p", "profile", "profile", "the profile to use"},
	{"c", "config", "file", "use this config file"},
	{"q", "quiet", "", "no progress lines on stderr"},
	{"h", "help", "", "print help"},
}

// localFlags are what a command that never connects takes.
var localFlags = []flagDoc{commonFlags[1], commonFlags[2], commonFlags[3]}

// tuiFlags are the flags without a command.
var tuiFlags = []flagDoc{
	{"p", "profile", "profile", "open this profile"},
	{"c", "config", "file", "use this config file"},
	{"", "notify", strings.Join(cli.NotifyModes, "|"), "how to announce a finished job"},
	{"", "theme", "default|terminal|light|solarized-dark|gruvbox", "colour theme"},
	{"", "mouse", "", "click and scroll in the browser"},
	{"v", "version", "", "print the version"},
	{"h", "help", "", "print help"},
}

// commandDocs is one line of help per command.
var commandDocs = map[string]string{
	"ls": "list buckets, a folder or every key", "cat": "write an object to stdout",
	"cp": "copy to, from or within S3", "mv": "move within S3", "rm": "delete objects",
	"presign": "print a presigned link", "stat": "show an object's properties",
	"du": "total sizes by folder", "find": "list keys matching conditions",
	"sync": "make one side match the other", "profiles": "list the configured profiles",
	"completion": "print a shell completion script",
}

// flagsFor lists the flags of a command. A test holds it to what parse takes
// and what the command's own help says.
func flagsFor(cmd string) []flagDoc {
	s := specs[cmd]
	var out []flagDoc
	add := func(on bool, f ...flagDoc) {
		if on {
			out = append(out, f...)
		}
	}
	add(s.recursive, flagDoc{"r", "recursive", "", "everything under the folder"})
	add(s.noClobber, flagDoc{"n", "no-clobber", "", "leave existing destinations alone"})
	add(s.expires, flagDoc{"e", "expires", "text", "how long the link works"})
	add(s.put, flagDoc{"", "put", "", "an upload link"})
	add(s.qr, flagDoc{"", "qr", "", "also draw a QR code"})
	add(s.human, flagDoc{"H", "human", "", "sizes as 1.5 MiB"})
	add(s.depth, flagDoc{"d", "depth", "text", "folder levels to break down by"})
	add(s.find,
		flagDoc{"", "name", "text", "key or base name matches this pattern"},
		flagDoc{"", "where", "text", "filter query, such as size:>1G"},
		flagDoc{"", "larger", "text", "bigger than this size"},
		flagDoc{"", "smaller", "text", "smaller than this size"},
		flagDoc{"", "newer", "text", "modified after this time"},
		flagDoc{"", "older", "text", "modified before this time"})
	add(s.sync,
		flagDoc{"", "job", "text", "run this saved job"},
		flagDoc{"", "jobs", "", "list the saved jobs"},
		flagDoc{"", "delete", "", "delete what the source lacks"},
		flagDoc{"", "checksum", "", "compare by checksum"},
		flagDoc{"", "exclude", "text", "leave out matching paths"},
		flagDoc{"", "two-way", "", "both sides may change"},
		flagDoc{"", "conflicts", "leave|newer|local|remote", "how to settle two-way conflicts"},
		flagDoc{"", "dry-run", "", "only print the plan"})
	add(s.permanent, flagDoc{"", "permanent", "", "bypass the trash of a safe-delete profile"})
	add(s.tail,
		flagDoc{"", "tail", "text", "only the last lines"},
		flagDoc{"f", "follow", "", "keep printing what is added"},
		flagDoc{"", "interval", "text", "how often to look while following"})
	add(s.json, flagDoc{"", "json", "", "machine-readable output"})
	if s.local {
		return append(out, localFlags...)
	}
	return append(out, commonFlags...)
}

// profileRecord is one line of `profiles --json`. It never carries a key.
type profileRecord struct {
	Name      string `json:"name"`
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region,omitempty"`
	ReadOnly  bool   `json:"read_only"`
	Anonymous bool   `json:"anonymous"`
}

func (r *runner) profiles(list []*cfg.Config) {
	for _, p := range list {
		rec := profileRecord{Name: p.Name, Endpoint: p.BaseUrl, ReadOnly: p.ReadOnly, Anonymous: p.Anonymous}
		if u, err := url.Parse(p.BaseUrl); err == nil {
			rec.Endpoint = u.Redacted()
		}
		if p.Region != nil {
			rec.Region = *p.Region
		}
		var flags []string
		if p.ReadOnly {
			flags = append(flags, "read-only")
		}
		if p.Anonymous {
			flags = append(flags, "anonymous")
		}
		r.emit(rec, "%s\t%s\t%s\n", rec.Name, rec.Endpoint, strings.Join(flags, ","))
	}
}

// complete prints the s3:// URIs that continue a partial one, one level deep.
// It prints nothing at all when anything goes wrong or takes too long: its
// reader is a shell in the middle of drawing the user's command line.
func complete(o opts, env Env) {
	if len(o.args) != 1 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), completeTimeout)
	defer cancel()
	found := make(chan []string, 1)
	go func() { found <- completeURIs(ctx, o, env) }()
	select {
	case uris := <-found:
		for _, u := range uris {
			fmt.Fprintln(env.Stdout, u)
		}
	case <-ctx.Done():
	}
}

func completeURIs(ctx context.Context, o opts, env Env) []string {
	r := &runner{o: o, env: env}
	params := cfg.NewParams(o.config)
	if params.LoadErr != nil {
		return nil
	}
	prof, err := profile.Resolve(params.Config, o.profile, true)
	if err != nil {
		return nil
	}
	mdl, err := r.open(prof)
	if err != nil {
		return nil
	}
	rest, ok := strings.CutPrefix(o.args[0], cli.URIScheme)
	if !ok {
		return nil
	}
	var out []string
	add := func(uri string) {
		// A control character cannot be typed back, and a newline would read
		// as two candidates.
		if len(out) < completeMax && !strings.ContainsFunc(uri, unicode.IsControl) {
			out = append(out, uri)
		}
	}
	bucket, key, inBucket := strings.Cut(rest, "/")
	if !inBucket {
		buckets, err := mdl.ListBuckets(ctx)
		if err != nil {
			return nil
		}
		for _, b := range buckets {
			if strings.HasPrefix(aws(b.Key), bucket) {
				add(cli.FormatS3URI(aws(b.Key), ""))
			}
		}
		return out
	}
	err = mdl.ListStream(ctx, key, model.BucketObject(bucket), func(page []*model.Object, _ int) bool {
		for _, ob := range page {
			add(cli.FormatS3URI(bucket, aws(ob.FullPath)))
		}
		return len(out) < completeMax
	})
	if err != nil {
		return nil
	}
	return out
}

// completionScript writes one shell's script.
func completionScript(w io.Writer, shell string) error {
	switch shell {
	case "bash":
		bashCompletion(w)
	case "zsh":
		zshCompletion(w)
	case "fish":
		fishCompletion(w)
	default:
		return usagef("completion for %q: want bash, zsh or fish", shell)
	}
	return nil
}

// flagWords is every spelling of the flags, for a word list.
func flagWords(fs []flagDoc) string {
	var out []string
	for _, f := range fs {
		if f.short != "" {
			out = append(out, "-"+f.short)
		}
		out = append(out, "--"+f.long)
	}
	return strings.Join(out, " ")
}

// valueCases is a case arm for every flag of any command that takes a value,
// each running what emit makes of its kind.
func valueCases(indent string, emit func(kind string) string) string {
	arms := map[string][]string{}
	var order []string
	for _, fs := range append([][]flagDoc{tuiFlags}, allFlags()...) {
		for _, f := range fs {
			if f.arg == "" {
				continue
			}
			names := []string{"--" + f.long}
			if f.short != "" {
				names = append(names, "-"+f.short)
			}
			if arms[f.arg] == nil {
				order = append(order, f.arg)
			}
			for _, n := range names {
				if !slices.Contains(arms[f.arg], n) {
					arms[f.arg] = append(arms[f.arg], n)
				}
			}
		}
	}
	var b strings.Builder
	for _, kind := range order {
		fmt.Fprintf(&b, "%s%s) %s ;;\n", indent, strings.Join(arms[kind], "|"), emit(kind))
	}
	return b.String()
}

func allFlags() [][]flagDoc {
	var out [][]flagDoc
	for _, c := range Commands {
		out = append(out, flagsFor(c))
	}
	return out
}

func bashCompletion(w io.Writer) {
	var flags strings.Builder
	for _, c := range Commands {
		fmt.Fprintf(&flags, "    %s) flags=%q ;;\n", c, flagWords(flagsFor(c)))
	}
	values := valueCases("    ", func(kind string) string {
		switch kind {
		case "profile":
			return `__s3duck_tui_offer "$(s3duck-tui profiles "${conf[@]}" 2>/dev/null | cut -f1)"; return`
		case "file", "text":
			return "return"
		}
		return fmt.Sprintf(`__s3duck_tui_offer $'%s'; return`, strings.ReplaceAll(kind, "|", `\n`))
	})
	fmt.Fprintf(w, `# bash completion for s3duck-tui
# Load it with: source <(s3duck-tui completion bash)

# __s3duck_tui_offer LIST: the lines of LIST that continue $cur, quoted for the
# command line. Readline starts a new word after a colon, so what it already
# has of "s3://…" is cut off.
__s3duck_tui_offer() {
  local line cut=""
  [[ $cur == *:* && $COMP_WORDBREAKS == *:* ]] && cut=${cur%%"${cur##*:}"}
  while IFS= read -r line; do
    [[ -n $line && $line == "$cur"* ]] || continue
    [[ $line == s3://* && $line == */ ]] && compopt -o nospace 2>/dev/null
    line=${line#"$cut"}
    COMPREPLY+=("$(printf %%q "$line")")
  done <<<"$1"
}

_s3duck_tui() {
  COMPREPLY=()
  local line=${COMP_LINE:0:COMP_POINT} words=() word cmd="" cur prev="" flags i
  local prof=() conf=()
  # The words as typed: COMP_WORDS is split at colons and equals signs.
  local re='^[[:space:]]*(([^[:space:]\\]|\\.)+)'
  while [[ $line =~ $re ]]; do
    word=${BASH_REMATCH[1]}
    line=${line#"${BASH_REMATCH[0]}"}
    word=${word//\\/}
    word=${word//[\"\']/}
    words+=("$word")
  done
  # Still on the last word unless a space follows it.
  if [[ -n $line || ${#words[@]} -lt 2 ]]; then words+=(""); fi
  cur=${words[${#words[@]}-1]}
  prev=${words[${#words[@]}-2]}
  for ((i = 1; i < ${#words[@]} - 1; i++)); do
    case ${words[i]} in
    -p|--profile) prof=(-p "${words[i+1]}") ;;
    --profile=*) prof=(-p "${words[i]#*=}") ;;
    -c|--config) conf=(-c "${words[i+1]}") ;;
    --config=*) conf=(-c "${words[i]#*=}") ;;
    esac
  done
  [[ ${#words[@]} -gt 2 ]] && cmd=${words[1]}

  case $prev in
%[1]s  esac

  case $cmd in
%[2]s    completion) __s3duck_tui_offer $'bash\nzsh\nfish'; return ;;
    *) flags=%[3]q ;;
  esac

  if [[ $cur == -* ]]; then
    __s3duck_tui_offer "${flags// /$'\n'}"
  elif [[ $cur == s3://* ]]; then
    __s3duck_tui_offer "$(s3duck-tui %[4]s "${conf[@]}" "${prof[@]}" -- "$cur" 2>/dev/null)"
  elif [[ ${#words[@]} -eq 2 ]]; then
    __s3duck_tui_offer $'%[5]s\ns3://'
  elif [[ -n $cur && s3:// == "$cur"* ]] || [[ -z $cur && $cmd != cp && $cmd != sync && $cmd != profiles ]]; then
    __s3duck_tui_offer s3://
  fi
}

complete -o default -F _s3duck_tui s3duck-tui
`, values, strings.Replace(flags.String(), fmt.Sprintf("    completion) flags=%q ;;\n", flagWords(flagsFor("completion"))), "", 1),
		flagWords(tuiFlags), completeCommand, strings.Join(Commands, `\n`))
}

func zshCompletion(w io.Writer) {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	spec := func(fs []flagDoc) string {
		var out []string
		for _, f := range fs {
			arg := ""
			switch f.arg {
			case "":
			case "profile":
				arg = ":profile:__s3duck_tui_profiles"
			case "file":
				arg = ":file:_files"
			case "text":
				arg = ":" + f.long + ": "
			default:
				arg = ":" + f.long + ":(" + strings.ReplaceAll(f.arg, "|", " ") + ")"
			}
			help := "[" + f.help + "]"
			long := "--" + f.long
			if f.arg != "" {
				long += "="
			}
			if f.short == "" {
				out = append(out, quote("*"+long+help+arg))
				continue
			}
			short := "-" + f.short
			if f.arg != "" {
				short += "+"
			}
			out = append(out, quote("*"+short+help+arg), quote("*"+long+help+arg))
		}
		return strings.Join(out, " ")
	}
	var cmds, arms strings.Builder
	for _, c := range Commands {
		fmt.Fprintf(&cmds, "    %s\n", quote(c+":"+commandDocs[c]))
		rest := " '*:location:__s3duck_tui_locations'"
		switch c {
		case "completion":
			rest = " '1:shell:(bash zsh fish)'"
		case "profiles":
			rest = ""
		}
		fmt.Fprintf(&arms, "    %s) _arguments -s -S %s%s ;;\n", c, spec(flagsFor(c)), rest)
	}
	fmt.Fprintf(w, `#compdef s3duck-tui
# zsh completion for s3duck-tui
# Install it as _s3duck-tui in a directory on $fpath, or load it with:
#   source <(s3duck-tui completion zsh)

# The -p and -c already on the command line, for the calls below.
__s3duck_tui_given() {
  local i
  given=()
  for ((i = 2; i < CURRENT; i++)); do
    case ${words[i]} in
    -p|--profile) [[ $1 == all ]] && given+=(-p "${(Q)words[i+1]}") ;;
    --profile=*) [[ $1 == all ]] && given+=(-p "${(Q)words[i]#*=}") ;;
    -c|--config) given+=(-c "${(Q)words[i+1]}") ;;
    --config=*) given+=(-c "${(Q)words[i]#*=}") ;;
    esac
  done
}

__s3duck_tui_profiles() {
  local -a given names
  __s3duck_tui_given
  names=("${(@f)$(s3duck-tui profiles $given 2>/dev/null | cut -f1)}")
  names=(${names:#})
  compadd -a names
}

__s3duck_tui_locations() {
  local -a given uris
  if [[ $PREFIX == s3://* ]]; then
    __s3duck_tui_given all
    uris=("${(@f)$(s3duck-tui %[1]s $given -- "${(Q)PREFIX}" 2>/dev/null)}")
    uris=(${uris:#})
    compadd -S '' -a uris
  else
    compadd -S '' s3://
    _files
  fi
}

_s3duck-tui() {
  local -a commands
  commands=(
%[2]s  )
  if ((CURRENT == 2)) && [[ $PREFIX != -* ]]; then
    _describe command commands
    __s3duck_tui_locations
    return
  fi
  case ${words[2]} in
%[3]s    *) _arguments -s -S %[4]s '*:location:__s3duck_tui_locations' ;;
  esac
}

if [[ ${funcstack[1]} == _s3duck-tui ]]; then
  _s3duck-tui "$@"
else
  compdef _s3duck-tui s3duck-tui
fi
`, completeCommand, cmds.String(), arms.String(), spec(tuiFlags))
}

func fishCompletion(w io.Writer) {
	quote := func(s string) string {
		return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
	}
	fmt.Fprintf(w, `# fish completion for s3duck-tui
# Install it as ~/.config/fish/completions/s3duck-tui.fish, or load it with:
#   s3duck-tui completion fish | source

# The -c (and with "all" the -p) already on the command line.
function __s3duck_tui_given
    set -l words (commandline -opc)
    for i in (seq 2 (count $words))
        switch $words[$i]
            case -c --config
                test (math $i + 1) -le (count $words); and printf '%%s\n' -c $words[(math $i + 1)]
            case '--config=*'
                printf '%%s\n' -c (string replace -r '^[^=]*=' '' -- $words[$i])
            case -p --profile
                test "$argv[1]" = all; and test (math $i + 1) -le (count $words); and printf '%%s\n' -p $words[(math $i + 1)]
            case '--profile=*'
                test "$argv[1]" = all; and printf '%%s\n' -p (string replace -r '^[^=]*=' '' -- $words[$i])
        end
    end
end

function __s3duck_tui_profiles
    s3duck-tui profiles (__s3duck_tui_given) 2>/dev/null | string replace -r '\t.*' ''
end

function __s3duck_tui_locations
    set -l cur (commandline -ct | string unescape --style=script)
    if string match -q 's3://*' -- "$cur"
        s3duck-tui %s (__s3duck_tui_given all) -- "$cur" 2>/dev/null
    else
        echo s3://
    end
end

function __s3duck_tui_no_command
    set -l words (commandline -opc)
    test (count $words) -lt 2; or not contains -- $words[2] %s
end

function __s3duck_tui_command
    set -l words (commandline -opc)
    test (count $words) -ge 2; and test "$words[2]" = $argv[1]
end

complete -c s3duck-tui -a '(__s3duck_tui_locations)'
`, completeCommand, strings.Join(Commands, " "))
	flagLines := func(cond string, fs []flagDoc) {
		for _, f := range fs {
			fmt.Fprintf(w, "complete -c s3duck-tui -n %s", quote(cond))
			if f.short != "" {
				fmt.Fprintf(w, " -s %s", f.short)
			}
			fmt.Fprintf(w, " -l %s -d %s", f.long, quote(f.help))
			switch f.arg {
			case "":
			case "profile":
				fmt.Fprint(w, " -x -a '(__s3duck_tui_profiles)'")
			case "file":
				fmt.Fprint(w, " -r -F")
			case "text":
				fmt.Fprint(w, " -x")
			default:
				fmt.Fprintf(w, " -x -a %s", quote(strings.ReplaceAll(f.arg, "|", " ")))
			}
			fmt.Fprintln(w)
		}
	}
	flagLines("__s3duck_tui_no_command", tuiFlags)
	for _, c := range Commands {
		fmt.Fprintf(w, "complete -c s3duck-tui -n %s -a %s -d %s\n", quote("test (count (commandline -opc)) -eq 1"), c, quote(commandDocs[c]))
		flagLines("__s3duck_tui_command "+c, flagsFor(c))
	}
	fmt.Fprintf(w, "complete -c s3duck-tui -n %s -x -a 'bash zsh fish'\n", quote("__s3duck_tui_command completion"))
}
