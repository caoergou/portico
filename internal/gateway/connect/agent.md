# Tollarch coding assistant setup

Gateway: `{{base}}`

## Rules (read first)

- Never print, read, or echo any Tollarch key, token, or credentials file (such as `credentials.json` or `tollarch.env`) into chat.
- Never ask the member to paste a key or connect code into chat.
- Change only the files and settings named by `tollarch setup` or `tollarch reset`. Do not edit unrelated client settings.
- If any command fails, stop immediately and report the exact command and error message.

## Step 1 — Ensure `tollarch` is installed

Check whether `tollarch` is already available:

- macOS / Linux: run `command -v tollarch`. If it is missing, check `~/.local/bin/tollarch` and add `export PATH="$HOME/.local/bin:$PATH"` for this session.
- Windows (PowerShell): run `Get-Command tollarch -ErrorAction SilentlyContinue`. If it is missing, check `$env:LOCALAPPDATA\Tollarch\bin\tollarch.exe`.

If `tollarch` is there, update it first, because the settings that older versions wrote do not work in every client:

```sh
{{update}}
```

Otherwise install it from this gateway:

- macOS / Linux:

```sh
{{install.sh}}
```

- Windows (PowerShell):

```powershell
{{install.ps1}}
```

When the folder of `tollarch` is not on `PATH`, the installer adds two lines to the member's shell profile, `# Added by the tollarch installer` and an `export PATH` line, and prints `Added to PATH in <file>`. On Windows it adds the folder to the user `Path`. Tell the member which file changed. With `--no-modify-path` (`-NoModifyPath` in PowerShell) it changes neither. In this session, add the folder to `PATH` yourself before you continue.

If the installer says that no `tollarch` is available for this system, stop and send the member to Manual setup at `{{base}}/connect/tools`.

## Step 2 — Sign in without a key in chat

Run `tollarch status`. If it names an account on this gateway, go to step 3.

Otherwise `tollarch login` prints a link and a short code, and then waits up to 10 minutes until the member selects **Allow** in a browser. It saves a personal key on this computer and never prints it. The member needs the link while the command still runs, so choose the way that fits your tool:

- **Your tool returns while a command still runs, or can run one in the background** and read its output meanwhile. Start the sign-in that way, read the link, give it to the member, and then wait for the same command to end:

```sh
{{login}} --no-browser
```

- **Your tool shows output only when a command ends.** Then send the output to a file, and read the file while the sign-in waits. The file holds the link and the code, no key:

```sh
log=$(mktemp); {{login}} --no-browser >"$log" 2>&1 &
sleep 3; cat "$log"
```

In PowerShell:

```powershell
$log = (New-TemporaryFile).FullName
Start-Process tollarch "{{login.args}} --no-browser" -WindowStyle Hidden -RedirectStandardOutput $log -RedirectStandardError "$log.err"
Start-Sleep 3; Get-Content $log, "$log.err"
```

Give the member only the link (`{{base}}/cli/login?code=...`) and the code. Ask them to check that the page shows the same code and this computer. The sign-in is complete when the command prints `Signed in as ...`, or when `tollarch status` names the account; check every few seconds instead of starting a second sign-in.

On the member's own desktop you can leave out `--no-browser`. The command then opens the page in their browser too.

## Step 3 — Preview, then apply (with automatic backup)

Supported `<client>` values: `claude` (alias: `claude-code`), `codex`, `opencode`, `pi`, `gemini-cli` (alias: `gemini`), `dsh`, or `all`.

GUI-only tools (`cursor`, `cherry-studio`, `open-webui`, `dify`) are not edited automatically by `tollarch`; direct the member to Manual setup at `{{base}}/connect/tools`.

Add every option that the member's message names, such as `--model` or `--opus-model`, to both commands below. They are the models chosen on the Client setup page. Do not choose other models yourself. If the message names no model, `tollarch` recommends one.

First preview what would change without writing any files:

```sh
tollarch setup <client> [options] --dry-run
```

Show the preview to the member. It has only what `tollarch` writes, such as the model and the address. Your key and the other settings in these files stay hidden. Then apply the configuration (which automatically backs up existing settings before writing):

```sh
tollarch setup <client> [options]
```

## Step 4 — Verify & report

`tollarch status` asks only the gateway, so it does not show that the client works. Run the command that `tollarch setup` printed after `Verify:`, for example `claude -p "hi"`. It starts the client once and sends one short request, which is billed like any other. If your sandbox has no network, ask the member to run it.

- An answer from the model means that the setup works. `codex exec` can print two lines with `failed to refresh available models` before it. They do no harm.
- If it fails, report the message with its request ID. Do not change the settings yourself.

Then run the safe status check (it prints no keys or tokens):

```sh
tollarch status
```

Report to the member:

- which files changed (`Updated: ...`),
- where each backup is stored (`Backup: ...`),
- the model (`Model: ...`), any `Note: ...`, and whether the test request got an answer,
- the non-secret summary from `tollarch status` (account, gateway, default model, configured clients, and spending limits),
- that a client that was already open uses the new settings only after a restart.

## Undo — Remove Tollarch and restore previous settings

To remove Tollarch from one coding tool and restore its backed-up settings (and remove stored Tollarch credentials when no managed clients remain):

```sh
tollarch reset <client>
```

To remove Tollarch from every managed coding tool and remove stored credentials:

```sh
tollarch reset --all
```

If `tollarch reset` reports that later changes would be lost, stop and report the exact message before passing `--force`.
Report every `Restored:` and `Removed:` line, and whether stored Tollarch credentials were removed.

Undo leaves some things behind. Tell the member about them, and remove one only when they ask you to:

- **The personal key still works.** `tollarch reset` deletes only the copy on this computer. The member revokes the key at `{{base}}/keys`, where its name ends in `-tollarch`.
- **The program:** `~/.local/bin/tollarch`, or `%LOCALAPPDATA%\Tollarch\bin\tollarch.exe` on Windows.
- **The `PATH` entry:** in the shell profile, delete the line `# Added by the tollarch installer` and the line below it. On Windows, remove the folder from the user `Path`.
- **Copies of earlier settings:** files named `*.tollarch-backup-*` beside the settings of Claude Code and Codex, and the folder `~/.config/tollarch/backups`. A copy can contain the key.
