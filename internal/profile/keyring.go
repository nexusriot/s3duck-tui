package profile

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// keyringService is the name the secrets are filed under; the account is the
// profile's name.
const keyringService = "s3duck-tui"

// Keyring opens the operating system's credential store. It is reached
// through the tool the platform ships (secret-tool, security, PowerShell)
// rather than a library, which would bring cgo or D-Bus into the static
// builds. A machine without the tool gets an error that names it.
func Keyring() (Store, error) {
	switch runtime.GOOS {
	case "darwin":
		return needTool("security", "", macKeychain{})
	case "windows":
		return needTool("powershell", "", winCredentials{})
	default:
		return needTool("secret-tool", " (package libsecret-tools or libsecret)", secretTool{})
	}
}

func needTool(name, hint string, st Store) (Store, error) {
	if _, err := exec.LookPath(name); err != nil {
		return nil, fmt.Errorf("the OS keyring needs %s%s, which is not installed", name, hint)
	}
	return st, nil
}

// exitCode is the status a command ended with, -1 if it never ran.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// secretTool is libsecret's client: GNOME Keyring, KWallet, KeePassXC.
type secretTool struct{}

func (secretTool) Get(ctx context.Context, profile string) (string, error) {
	out, err := runCommand(ctx, []string{"secret-tool", "lookup", "service", keyringService, "account", profile}, "")
	secret := strings.TrimSuffix(out, "\n")
	if err != nil {
		// Status 1 with no message is its "not found".
		if exitCode(err) == 1 && strings.HasSuffix(err.Error(), "exit status 1") {
			return "", ErrNoSecret
		}
		return "", err
	}
	if secret == "" {
		return "", ErrNoSecret
	}
	return secret, nil
}

func (secretTool) Set(ctx context.Context, profile, secret string) error {
	// The secret goes in on stdin; an argument would be visible in ps.
	_, err := runCommand(ctx, []string{"secret-tool", "store", "--label", "s3duck-tui: " + profile,
		"service", keyringService, "account", profile}, secret)
	return err
}

func (secretTool) Delete(ctx context.Context, profile string) error {
	_, err := runCommand(ctx, []string{"secret-tool", "clear", "service", keyringService, "account", profile}, "")
	if err != nil && exitCode(err) == 1 && strings.HasSuffix(err.Error(), "exit status 1") {
		return ErrNoSecret
	}
	return err
}

// macKeychain is the login keychain.
type macKeychain struct{}

// notFound is the exit status for a missing entry: errSecItemNotFound as the
// security tool reports it, and what the PowerShell script is written to use.
const notFound = 44

func (macKeychain) Get(ctx context.Context, profile string) (string, error) {
	out, err := runCommand(ctx, []string{"security", "find-generic-password", "-s", keyringService, "-a", profile, "-w"}, "")
	if exitCode(err) == notFound {
		return "", ErrNoSecret
	}
	return strings.TrimSuffix(out, "\n"), err
}

func (macKeychain) Set(ctx context.Context, profile, secret string) error {
	if strings.ContainsAny(profile+secret, "\n\r") {
		return errors.New("a profile name or secret key with a line break cannot be stored")
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }
	// -i takes the command on stdin, which keeps the secret out of ps.
	_, err := runCommand(ctx, []string{"security", "-i"},
		fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", keyringService, quote(profile), quote(secret)))
	return err
}

func (macKeychain) Delete(ctx context.Context, profile string) error {
	_, err := runCommand(ctx, []string{"security", "delete-generic-password", "-s", keyringService, "-a", profile}, "")
	if exitCode(err) == notFound {
		return ErrNoSecret
	}
	return err
}

// winCredentials is the Windows Credential Manager, through its C API.
type winCredentials struct{}

// winPrelude declares the API and reads the target name and, for a write, the
// secret from stdin, so neither appears on a command line.
const winPrelude = `$ErrorActionPreference='Stop'
[Console]::InputEncoding=[Text.Encoding]::UTF8
[Console]::OutputEncoding=[Text.Encoding]::UTF8
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class S3DuckCred {
  [StructLayout(LayoutKind.Sequential, CharSet=CharSet.Unicode)]
  public struct CRED { public int Flags; public int Type; public string Target; public string Comment;
    public long Written; public int BlobSize; public IntPtr Blob; public int Persist; public int AttrCount;
    public IntPtr Attrs; public string Alias; public string User; }
  [DllImport("advapi32", CharSet=CharSet.Unicode, SetLastError=true)]
  public static extern bool CredReadW(string t, int type, int flags, out IntPtr c);
  [DllImport("advapi32", CharSet=CharSet.Unicode, SetLastError=true)]
  public static extern bool CredWriteW(ref CRED c, int flags);
  [DllImport("advapi32", CharSet=CharSet.Unicode, SetLastError=true)]
  public static extern bool CredDeleteW(string t, int type, int flags);
  [DllImport("advapi32")] public static extern void CredFree(IntPtr c);
  static int Err() { return Marshal.GetLastWin32Error() == 1168 ? 44 : 1; }
  public static int Get(string t) { IntPtr p; if (!CredReadW(t, 1, 0, out p)) return Err();
    CRED c = (CRED)Marshal.PtrToStructure(p, typeof(CRED));
    Console.Out.Write(Marshal.PtrToStringUni(c.Blob, c.BlobSize / 2)); CredFree(p); return 0; }
  public static int Set(string t, string s) { CRED c = new CRED(); c.Type = 1; c.Target = t; c.User = "s3duck-tui";
    c.Persist = 2; c.BlobSize = s.Length * 2; c.Blob = Marshal.StringToCoTaskMemUni(s);
    bool ok = CredWriteW(ref c, 0); int e = ok ? 0 : Err(); Marshal.ZeroFreeCoTaskMemUnicode(c.Blob); return e; }
  public static int Del(string t) { return CredDeleteW(t, 1, 0) ? 0 : Err(); }
}
'@
$t=[Console]::In.ReadLine()
`

func (winCredentials) run(ctx context.Context, profile, stdin, action string) (string, error) {
	if strings.ContainsAny(profile+stdin, "\n\r") {
		return "", errors.New("a profile name or secret key with a line break cannot be stored")
	}
	out, err := runCommand(ctx, []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", winPrelude + action},
		keyringService+":"+profile+"\n"+stdin+"\n")
	if exitCode(err) == notFound {
		return "", ErrNoSecret
	}
	return out, err
}

func (w winCredentials) Get(ctx context.Context, profile string) (string, error) {
	return w.run(ctx, profile, "", "exit [S3DuckCred]::Get($t)")
}

func (w winCredentials) Set(ctx context.Context, profile, secret string) error {
	_, err := w.run(ctx, profile, secret, "exit [S3DuckCred]::Set($t,[Console]::In.ReadLine())")
	return err
}

func (w winCredentials) Delete(ctx context.Context, profile string) error {
	_, err := w.run(ctx, profile, "", "exit [S3DuckCred]::Del($t)")
	return err
}
