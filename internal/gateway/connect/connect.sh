#!/bin/sh
set +x
set -eu
umask 077
base='@@TOLLARCH_BASE_URL@@'
client=
mode=apply
force=no
allow_http=no
install_only=no
login=no
modify_path=no
# The gateway writes 'install' here for /install.sh, which installs and signs in.
entry='connect'
if [ "$entry" = install ]; then
    install_only=yes
    login=yes
    modify_path=yes
    for tollarch_arg do
        case "$tollarch_arg" in
            --allow-http) allow_http=yes ;;
            --no-login) login=no ;;
            --no-modify-path) modify_path=no ;;
            *) printf '%s\n' 'Use --allow-http, --no-login or --no-modify-path.' >&2; exit 2 ;;
        esac
    done
    set --
fi
while [ "$#" -gt 0 ]; do
    case "$1" in
        --install-only) install_only=yes ;;
        --dry-run) mode=preview ;;
        --restore) mode=restore ;;
        --force) force=yes ;;
        --allow-http) allow_http=yes ;;
        --client)
            shift
            if [ "$#" -eq 0 ]; then
                printf '%s\n' 'Use --client claude|codex|opencode|pi|gemini-cli|dsh|all.' >&2
                exit 2
            fi
            client=$1 ;;
        *) printf '%s\n' 'Use --install-only, --client claude|codex|opencode|pi|gemini-cli|dsh|all, --dry-run, --restore, --force or --allow-http. Do not pass a connect code as an argument.' >&2; exit 2 ;;
    esac
    shift
done

if [ "$install_only" = yes ]; then
    if [ "$mode" != apply ] || [ -n "$client" ]; then
        printf '%s\n' 'Use --install-only on its own (optionally with --allow-http).' >&2
        exit 2
    fi
    mode=install
fi

snippet=''
if [ "$mode" != install ]; then
    if [ -z "$client" ]; then
        if command -v claude >/dev/null 2>&1 && command -v codex >/dev/null 2>&1; then
            printf '%s\n' 'Both clients are installed. Choose --client claude or --client codex.' >&2
            exit 2
        elif command -v claude >/dev/null 2>&1; then
            client=claude
        elif command -v codex >/dev/null 2>&1; then
            client=codex
        else
            printf '%s\n' 'No client detected. Use --install-only or --client claude|codex|opencode|pi|gemini-cli|dsh|all.' >&2
            exit 2
        fi
    fi
    case "$client" in
        claude) snippet=$(printf '{"env":{"ANTHROPIC_BASE_URL":"%s","ANTHROPIC_AUTH_TOKEN":"<TOLLARCH_API_KEY>","ANTHROPIC_MODEL":"<granted-model>"}}' "$base") ;;
        codex)
            # shellcheck disable=SC2016 # the shell that Codex starts expands these
            snippet=$(printf 'model = "<granted-responses-model>"\nmodel_provider = "tollarch"\nweb_search = "disabled"\n\n[model_providers.tollarch]\nname = "Tollarch"\nbase_url = "%s/v1"\nwire_api = "responses"\n\n[model_providers.tollarch.auth]\ncommand = "sh"\nargs = ["-c", ". \\"$HOME/.codex/tollarch.env\\" && printf %%s \\"$TOLLARCH_API_KEY\\""]' "$base") ;;
        opencode|pi|gemini-cli|dsh|all) ;;
        *) printf '%s\n' 'Use --client claude|codex|opencode|pi|gemini-cli|dsh|all.' >&2; exit 2 ;;
    esac
fi

case "$base" in
    http://*)
        if { [ "$mode" = apply ] || [ "$mode" = install ]; } && [ "$allow_http" != yes ]; then
            printf '%s\n' 'Use an HTTPS gateway, or rerun with --allow-http on a trusted network.' >&2
            exit 1
        fi ;;
esac

tollarch_detect_platform() {
    tollarch_raw_os=$(uname -s 2>/dev/null || printf '')
    tollarch_raw_arch=$(uname -m 2>/dev/null || printf '')
    case "$tollarch_raw_os" in
        Darwin) tollarch_bin_os=darwin ;;
        Linux) tollarch_bin_os=linux ;;
        *) return 1 ;;
    esac
    case "$tollarch_raw_arch" in
        arm64|aarch64) tollarch_bin_arch=arm64 ;;
        x86_64|amd64) tollarch_bin_arch=amd64 ;;
        *) return 1 ;;
    esac
    tollarch_bin_name="tollarch-${tollarch_bin_os}-${tollarch_bin_arch}"
    return 0
}

tollarch_sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}' | tr '[:upper:]' '[:lower:]'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}' | tr '[:upper:]' '[:lower:]'
    elif command -v openssl >/dev/null 2>&1; then
        openssl dgst -sha256 "$1" | awk '{print $NF}' | tr '[:upper:]' '[:lower:]'
    else
        return 1
    fi
}

tollarch_http_download() {
    tollarch_dl_url=$1
    tollarch_dl_dest=$2
    case "$base" in
        https://*)
            tollarch_http_code=$(curl --proto '=https' -sS --max-redirs 0 --connect-timeout 3 --max-time 60 -o "$tollarch_dl_dest" -w '%{http_code}' "$tollarch_dl_url" 2>/dev/null) || tollarch_http_code='000'
            ;;
        *)
            tollarch_http_code=$(curl -sS --max-redirs 0 --connect-timeout 3 --max-time 60 -o "$tollarch_dl_dest" -w '%{http_code}' "$tollarch_dl_url" 2>/dev/null) || tollarch_http_code='000'
            ;;
    esac
    [ "$tollarch_http_code" = "200" ]
}

tollarch_tmp_dir=''
tollarch_cleanup_tmp() {
    if [ -n "$tollarch_tmp_dir" ] && [ -d "$tollarch_tmp_dir" ]; then
        rm -rf "$tollarch_tmp_dir"
    fi
}

# Adds the folder to the shell's profile once and names the file. Sets
# tollarch_path_line, the line that does the same in the current terminal.
tollarch_add_to_path() {
    case "$tollarch_install_dir" in
        "$HOME"/*) tollarch_path_dir="\$HOME/${tollarch_install_dir#"$HOME"/}" ;;
        *) tollarch_path_dir=$tollarch_install_dir ;;
    esac
    tollarch_path_line="export PATH=\"${tollarch_path_dir}:\$PATH\""
    tollarch_profile=''
    case "${SHELL:-}" in
        */zsh) tollarch_profile="${ZDOTDIR:-$HOME}/.zshrc" ;;
        */bash)
            tollarch_profile="$HOME/.bashrc"
            # Terminals on macOS open login shells, which read only the first of these.
            if [ "$tollarch_bin_os" = darwin ]; then
                for tollarch_profile in "$HOME/.bash_profile" "$HOME/.bash_login" "$HOME/.profile" "$HOME/.bash_profile"; do
                    [ ! -e "$tollarch_profile" ] || break
                done
            fi ;;
        */fish)
            tollarch_profile="${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish"
            tollarch_path_line="set -gx PATH \"${tollarch_path_dir}\" \$PATH" ;;
        */sh|*/dash|*/ash|*/ksh) tollarch_profile="$HOME/.profile" ;;
    esac
    tollarch_path_saved=no
    # A folder name that a shell could expand is never written to a file.
    case "${tollarch_path_dir#"\$HOME"}" in
        /*[!A-Za-z0-9/._\ @+-]*|[!/]*) return 0 ;;
    esac
    if [ "$modify_path" != yes ] || [ -z "$tollarch_profile" ]; then return 0; fi
    tollarch_save_path "$tollarch_profile" || return 0
    # On Linux a login shell, for example over SSH, reads .bashrc only through its own profile.
    if [ "$tollarch_profile" = "$HOME/.bashrc" ]; then
        for tollarch_profile in "$HOME/.bash_profile" "$HOME/.bash_login" "$HOME/.profile"; do
            [ ! -e "$tollarch_profile" ] || break
        done
        grep -Fq bashrc "$tollarch_profile" 2>/dev/null || tollarch_save_path "$tollarch_profile" || return 0
    fi
    tollarch_path_saved=yes
}

# Adds tollarch_path_line to one file, once.
tollarch_save_path() {
    # Read before the write below: a file is never read and appended in one command.
    tollarch_gap=no
    [ ! -s "$1" ] || tollarch_gap=yes
    if grep -Fqx "$tollarch_path_line" "$1" 2>/dev/null; then
        printf '%s\n' "Already added to PATH in $1"
    elif mkdir -p "$(dirname "$1")" 2>/dev/null &&
        { [ "$tollarch_gap" = no ] || printf '\n'
          printf '%s\n' '# Added by the tollarch installer' "$tollarch_path_line"; } 2>/dev/null >>"$1"; then
        printf '%s\n' "Added to PATH in $1"
    else
        return 1
    fi
}

# The last lines of /install.sh: how to use tollarch in this terminal.
tollarch_print_path() {
    [ -n "$tollarch_path_line" ] || return 0
    if [ "$tollarch_path_saved" = yes ]; then
        printf '%s\n' 'New terminals find tollarch. To use it in this one, run:'
    else
        printf '%s\n' 'tollarch is not on your PATH. Run this line, and add it to your shell profile to keep it:'
    fi
    printf '  %s\n' "$tollarch_path_line"
}

# Signs in when a person can answer. Every way out names the next step.
tollarch_sign_in() {
    if "$tollarch_exec_bin" status 2>/dev/null </dev/null | grep -Fqx "Gateway: ${base}"; then
        printf '%s\n' 'Already signed in.' 'Next: tollarch setup claude (or codex, opencode, pi, gemini-cli, dsh)'
        tollarch_print_path
        return 0
    fi
    # This script may arrive on standard input, so the sign-in reads the terminal itself.
    if [ "$login" != yes ] || [ ! -t 1 ] || ! (: </dev/tty) 2>/dev/null; then
        tollarch_print_path
        printf '%s\n' 'Next: tollarch login'
        return 0
    fi
    set -- login --base "$base"
    if [ "$allow_http" = yes ]; then set -- "$@" --allow-http; fi
    tollarch_rc=0
    "$tollarch_exec_bin" "$@" </dev/tty || tollarch_rc=$?
    if [ "$tollarch_rc" -ne 0 ]; then
        printf '%s\n' 'tollarch is installed. To sign in, run: tollarch login' >&2
    fi
    tollarch_print_path
    return "$tollarch_rc"
}

# Install verified tollarch CLI onto user PATH (~/.local/bin/tollarch, 0755, no sudo).
tollarch_install_on_path() {
    tollarch_src=$1
    tollarch_install_dir=${TOLLARCH_INSTALL_DIR:-"$HOME/.local/bin"}
    if ! command -v mkdir >/dev/null 2>&1 || ! command -v cp >/dev/null 2>&1 || ! command -v mv >/dev/null 2>&1; then
        return 1
    fi
    if [ -L "$tollarch_install_dir" ]; then
        printf '%s\n' "Refusing to install into symlinked directory ${tollarch_install_dir}." >&2
        return 1
    fi
    mkdir -p "$tollarch_install_dir" || return 1
    tollarch_target="${tollarch_install_dir}/tollarch"
    tollarch_stage="${tollarch_install_dir}/.tollarch.tmp.$$"
    cp "$tollarch_src" "$tollarch_stage" || return 1
    chmod 0755 "$tollarch_stage" || { rm -f "$tollarch_stage"; return 1; }
    mv -f "$tollarch_stage" "$tollarch_target" || { rm -f "$tollarch_stage"; return 1; }
    printf '%s\n' "Installed: ${tollarch_target}"
    tollarch_path_line=''
    case ":${PATH:-}:" in
        *":${tollarch_install_dir}:"*) ;;
        *) if [ "$entry" = install ]; then
            tollarch_add_to_path
        else
            printf '%s\n' "Add to PATH: export PATH=\"${tollarch_install_dir}:\$PATH\""
        fi ;;
    esac
    tollarch_installed_bin=$tollarch_target
    return 0
}

# Prefer SHA-256 verified native tollarch binary; fall back to Python 3 only when native binary is not published.
tollarch_try_native() {
    if ! command -v curl >/dev/null 2>&1; then
        return 1
    fi
    if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1 && ! command -v openssl >/dev/null 2>&1; then
        return 1
    fi
    if ! tollarch_detect_platform; then
        return 1
    fi
    tollarch_tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/tollarch-cli.XXXXXX" 2>/dev/null) || return 1
    trap 'tollarch_cleanup_tmp' EXIT HUP INT TERM

    tollarch_sums_file="$tollarch_tmp_dir/SHA256SUMS"
    if ! tollarch_http_download "${base}/connect/bin/SHA256SUMS" "$tollarch_sums_file"; then
        tollarch_cleanup_tmp
        tollarch_tmp_dir=''
        return 1
    fi
    tollarch_expected_sha=$(awk -v f="$tollarch_bin_name" '{ name=$2; sub(/^\*/, "", name); if (name == f) { print $1; exit } }' "$tollarch_sums_file" | tr '[:upper:]' '[:lower:]')
    if ! printf '%s\n' "$tollarch_expected_sha" | grep -Eq '^[0-9a-f]{64}$'; then
        tollarch_cleanup_tmp
        tollarch_tmp_dir=''
        return 1
    fi

    tollarch_bin_path="$tollarch_tmp_dir/$tollarch_bin_name"
    if ! tollarch_http_download "${base}/connect/bin/${tollarch_bin_os}/${tollarch_bin_arch}" "$tollarch_bin_path"; then
        tollarch_cleanup_tmp
        tollarch_tmp_dir=''
        return 1
    fi
    tollarch_actual_sha=$(tollarch_sha256 "$tollarch_bin_path" || printf '')
    if [ "$tollarch_actual_sha" != "$tollarch_expected_sha" ]; then
        tollarch_cleanup_tmp
        tollarch_tmp_dir=''
        printf '%s\n' "SHA-256 checksum verification failed for ${tollarch_bin_name}; aborting without fallback." >&2
        exit 1
    fi
    chmod 0755 "$tollarch_bin_path" || {
        tollarch_cleanup_tmp
        tollarch_tmp_dir=''
        return 1
    }

    tollarch_exec_bin=$tollarch_bin_path
    if [ "$mode" != preview ]; then
        tollarch_installed_bin=''
        if tollarch_install_on_path "$tollarch_bin_path"; then
            tollarch_exec_bin=$tollarch_installed_bin
        elif [ "$mode" = install ]; then
            tollarch_cleanup_tmp
            tollarch_tmp_dir=''
            printf '%s\n' 'Could not install tollarch into ~/.local/bin.' >&2
            exit 1
        fi
    fi

    if [ "$mode" = install ]; then
        # Remember this gateway so 'tollarch login' needs no address.
        if [ "$allow_http" = yes ]; then
            "$tollarch_exec_bin" login --save-gateway --base "$base" --allow-http >/dev/null 2>&1 </dev/null || true
        else
            "$tollarch_exec_bin" login --save-gateway --base "$base" >/dev/null 2>&1 </dev/null || true
        fi
        tollarch_cleanup_tmp
        tollarch_tmp_dir=''
        if [ "$entry" = install ]; then
            tollarch_rc=0
            tollarch_sign_in || tollarch_rc=$?
            exit "$tollarch_rc"
        fi
        printf '%s\n' 'Next: tollarch login'
        exit 0
    fi

    if [ "$mode" = restore ]; then
        set -- reset "$client"
        if [ "$force" = yes ]; then
            set -- "$@" --force
        fi
    else
        set -- setup "$client" --base "$base"
        if [ "$mode" = preview ]; then
            set -- "$@" --dry-run
        fi
        if [ "$force" = yes ]; then
            set -- "$@" --force
        fi
        if [ "$allow_http" = yes ]; then
            set -- "$@" --allow-http
        fi
    fi

    tollarch_rc=0
    if [ -t 3 ] && [ ! -t 0 ]; then
        "$tollarch_exec_bin" "$@" <&3 || tollarch_rc=$?
    else
        "$tollarch_exec_bin" "$@" || tollarch_rc=$?
    fi
    tollarch_cleanup_tmp
    tollarch_tmp_dir=''
    exit "$tollarch_rc"
}

tollarch_try_native || true
if [ "$mode" = install ]; then
    printf '%s\n' "Native tollarch binary is unavailable at ${base}/connect/bin. See ${base}/connect/tools for other ways to set up." >&2
    exit 1
fi
# /install.sh ends here. What follows sets up a client without the binary.
case "$client" in
    claude|codex) ;;
    *)
        printf '%s\n' "Native tollarch binary is unavailable for --client ${client}. See ${base}/connect/tools for other ways to set up." >&2
        exit 1 ;;
esac
if ! command -v python3 >/dev/null 2>&1; then
    printf '%s\n' "$snippet" >&2
    [ "$client" != codex ] || printf '%s\n' 'Save this line in ~/.codex/tollarch.env: export TOLLARCH_API_KEY=<TOLLARCH_API_KEY>' >&2
    printf '%s\n' 'Native binary unavailable. Install Python 3, download tollarch from the portal, or configure manually. No files changed.' >&2
    exit 1
fi
input='pipe'
if [ -t 0 ] || [ -t 3 ]; then input='tty'; fi
exec python3 -I -c 'import os; exec(os.fdopen(4).read())' "$base" "$client" "$mode" "$force" "$snippet" "$input" 4<<'TOLLARCH_PY'
import hashlib
import json
import os
from pathlib import Path
import re
import socket
import sys
import tempfile
import time
import urllib.error
import urllib.request

base, client, mode, force, template, input_mode = sys.argv[1:]
root = Path.home() / ('.claude' if client == 'claude' else '.codex')
config = root / ('settings.json' if client == 'claude' else 'config.toml')
envfile = root / 'tollarch.env'
state = root / '.tollarch-connect.json'
files = [config] if client == 'claude' else [config, envfile]
windows = input_mode == 'windows'
restore_command = 'tollarch reset ' + client
marker = f'# tollarch: written by Tollarch; undo with {restore_command}\n'
if windows and client == 'claude':
    template = json.dumps({'env': {
        'ANTHROPIC_BASE_URL': base, 'ANTHROPIC_AUTH_TOKEN': '<TOLLARCH_API_KEY>',
        'ANTHROPIC_MODEL': '<granted-model>',
    }})
claude_keys = {'ANTHROPIC_BASE_URL', 'ANTHROPIC_AUTH_TOKEN', 'ANTHROPIC_MODEL',
               'ANTHROPIC_DEFAULT_OPUS_MODEL', 'ANTHROPIC_DEFAULT_SONNET_MODEL',
               'ANTHROPIC_DEFAULT_HAIKU_MODEL', 'CLAUDE_CODE_SUBAGENT_MODEL'}


# Codex disables web search by default for cross-protocol and unpriced routes.
web_search_off = 'web_search = "disabled"\n'


def codex_toml(model, keep_web_search=False):
    """The same text as CodexTOML/CodexTOMLWithWebSearch in internal/clientcfg; a test compares them."""
    command, args, wait = 'sh', ['-c', '. "$HOME/.codex/tollarch.env" && printf %s "$TOLLARCH_API_KEY"'], ''
    if windows:
        command, wait = 'powershell', 'timeout_ms = 15000\n'
        args = ['-NoProfile', '-NonInteractive', '-Command', 'Get-Content -Raw (Join-Path $HOME .codex/tollarch.env)']
    search_line = '' if keep_web_search else web_search_off
    return (f'model = {json.dumps(model)}\nmodel_provider = "tollarch"\n{search_line}\n[model_providers.tollarch]\nname = "Tollarch"\n'
            f'base_url = {json.dumps(base + "/v1")}\nwire_api = "responses"\n\n[model_providers.tollarch.auth]\n'
            f'command = {json.dumps(command)}\nargs = {json.dumps(args)}\n{wait}')


if client == 'codex':
    template = codex_toml('<granted-responses-model>').rstrip('\n')

class SetupError(Exception):
    pass


def read(path):
    if path.is_symlink() or (path.exists() and not path.is_file()):
        raise SetupError('Config or backup is not a regular file; configure manually.')
    return path.read_bytes() if path.exists() else None


def atomic(path, data):
    if data is None:
        path.unlink(missing_ok=True)
        return
    fd, name = tempfile.mkstemp(dir=root, prefix='.tollarch-')
    try:
        with os.fdopen(fd, 'wb') as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(name, path)
    finally:
        Path(name).unlink(missing_ok=True)


def digest(data):
    return None if data is None else hashlib.sha256(data).hexdigest()


def json_bytes(doc):
    return (json.dumps(doc, indent=2, ensure_ascii=False) + '\n').encode()


def claude_merge(raw, snippet, key):
    doc = json.loads(raw or b'{}')
    current = doc.setdefault('env', {})
    old = {k: v for k, v in current.items() if k in claude_keys}
    new = {k: v for k, v in json.loads(snippet)['env'].items() if k in claude_keys}
    new['ANTHROPIC_AUTH_TOKEN'] = key
    current.update(new)
    return json_bytes(doc), old, dict(old, **new)


scope = {'': {'model', 'model_provider'}, 'model_providers.tollarch': {'name', 'base_url', 'env_key', 'wire_api'},
         'model_providers.tollarch.auth': {'command', 'args', 'timeout_ms'}}
# Older versions did not write these, so adding one by hand is a repair.
added_later = {'model_providers.tollarch.name'} | {'model_providers.tollarch.auth.' + k for k in ('command', 'args', 'timeout_ms')}
# The member's choice about web search, also as an older switch of Codex. It is written once and never compared.
web_search = ('', 'web_search')
own_search = re.compile(r'web_search\s*=|features\.web_search(?:_cached|_request)?\s*=\s*true\b')
other_auth = re.compile(r'auth\s*[.=]|experimental_bearer_token\s*=|requires_openai_auth\s*=\s*true')
key_file = re.compile(rb'(?:# tollarch:[^\n]*\n)?(?:export TOLLARCH_API_KEY=)?tla_[A-Za-z0-9_-]+\s*')
string = r'"(?:[^"\\]|\\.)*"|\'[^\']*\''
assignment = re.compile(r'^(\s*)([\w.-]+)(\s*=\s*)(' + string + r'|\[(?:[^\]"\']|' + string + r')*\]|\d+)(\s*(?:#.*)?)$')
quoted = re.compile(r'"(?:[^"\\]|\\.)*"|\'[^\']*\'|#.*')


def toml_locations(lines):
    section, starts, found, depth, triple = '', {'': 0}, {}, 0, None
    for i, line in enumerate(lines):
        if triple:
            if triple in line:
                triple = None
            continue
        text = line.lstrip()
        if not depth and text.startswith('['):
            header = re.fullmatch(r'\[\s*([\w.-]+)\s*\]\s*(?:#.*)?', text.rstrip())
            section = header[1] if header else '?'
            if (section == '?' and re.search(r'model_providers|tollarch', text)) or section in starts and section in scope:
                raise SetupError('Unsupported Tollarch TOML table; configure manually.')
            starts[section] = i + 1
            continue
        if not depth and not text.startswith('#') and '=' in text:
            lhs = text.split('=', 1)[0].strip()
            key = lhs.strip('"\'')
            if own_search.match((section + '.').lstrip('.') + key + text[text.index('='):]):
                found[web_search] = (i, assignment.fullmatch(line.rstrip('\r\n')))
            elif key in scope.get(section, ()):
                match = assignment.fullmatch(line.rstrip('\r\n'))
                if not match or (section, key) in found:
                    raise SetupError('Unsupported Tollarch TOML key syntax; configure manually.')
                found[section, key] = (i, match)
            elif section in ('', 'model_providers') and ('model_providers' in lhs or 'tollarch' in lhs):
                raise SetupError('Unsupported provider TOML assignment; configure manually.')
            elif section == 'model_providers.tollarch' and other_auth.match(text):
                raise SetupError('Remove ' + key + ' from [model_providers.tollarch] in ~/.codex/config.toml, then run setup again. '
                                 'Codex does not accept it together with the settings of tollarch.')
        if not text.startswith('#'):
            triple = next((d for d in ('"' * 3, "'" * 3) if line.count(d) % 2), None)
        if triple is None:
            syntax = quoted.sub('', line)
            depth += sum(syntax.count(c) for c in '[{') - sum(syntax.count(c) for c in ']}')
    if triple or depth:
        raise SetupError('Could not locate TOML settings safely; configure manually.')
    return starts, found


def keeps_web_search(raw):
    """Whether config.toml has another choice about web search than the one that setup would write."""
    _, found = toml_locations((raw or b'').decode().splitlines(keepends=True))
    _, match = found.get(web_search, (0, None))
    return web_search in found and not (match and match[4][1:-1] == 'disabled')


def manual_web_search_disabled(raw):
    """Whether config.toml has a member-written web_search = disabled line without a Tollarch marker."""
    lines = (raw or b'').decode().splitlines(keepends=True)
    _, found = toml_locations(lines)
    if web_search not in found:
        return False
    i, match = found[web_search]
    if not match or match[4][1:-1] != 'disabled':
        return False
    return not (i and lines[i-1].startswith('# tollarch: written by Tollarch'))


def toml_merge(raw, snippet):
    lines = (raw or b'').decode().splitlines(keepends=True)
    starts, found = toml_locations(lines)
    _, wanted = toml_locations(snippet.splitlines(keepends=True))
    if lines and not lines[-1].endswith('\n'):
        lines[-1] += '\n'
    # Codex refuses env_key next to an auth command, and it needs a variable that a new terminal does not have.
    if ('model_providers.tollarch', 'env_key') in found:
        i, _ = found['model_providers.tollarch', 'env_key']
        lines[i] = ''
        if i and lines[i-1] == marker:
            lines[i-1] = ''
    # Remove only a previous Tollarch-written web_search = "disabled" line when switching to a bounded model.
    if web_search not in wanted and web_search in found:
        i, old = found[web_search]
        if old and old[4][1:-1] == 'disabled' and i and lines[i-1].startswith('# tollarch: written by Tollarch'):
            lines[i] = ''
            lines[i-1] = ''
    inserts = {}
    for (section, key), (_, new) in wanted.items():
        if (section, key) == web_search and web_search in found:
            continue
        if (section, key) in found:
            i, old = found[section, key]
            prefix = '' if i and lines[i-1] == marker else marker
            lines[i] = prefix + old[1] + key + old[3] + new[4] + old[5] + ('\r\n' if lines[i].endswith('\r\n') else '\n')
        else:
            inserts.setdefault(section, []).append(marker + key + ' = ' + new[4] + '\n')
    for section in sorted(inserts, key=lambda k: (starts.get(k, len(lines)), bool(k)), reverse=True):
        text = ''.join(inserts[section])
        if section not in starts:
            text = '\n' + marker + '[' + section + ']\n' + text
        lines.insert(starts.get(section, len(lines)), text)
    values = lambda source: {'.'.join(k): match[4] for k, (_, match) in source.items() if k != web_search}
    return ''.join(lines).encode(), values(found), values(wanted)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def exchange(code):
    host = re.sub(r'[^A-Za-z0-9.-]', '-', socket.gethostname())[:63].lstrip('.-') or 'localhost'
    payload = dict(code=code, hostname=host, client=client)
    model = os.environ.pop('TOLLARCH_CONNECT_MODEL', '')
    if model:
        payload['model'] = model
    slot_vars = (
        ('TOLLARCH_CONNECT_OPUS_MODEL', 'opus_model'),
        ('TOLLARCH_CONNECT_SONNET_MODEL', 'sonnet_model'),
        ('TOLLARCH_CONNECT_HAIKU_MODEL', 'haiku_model'),
        ('TOLLARCH_CONNECT_SUBAGENT_MODEL', 'subagent_model'),
    )
    for env_key, field in slot_vars:
        val = os.environ.pop(env_key, '')
        if client == 'claude' and val:
            payload[field] = val
    body = json.dumps(payload).encode()
    request = urllib.request.Request(base + '/connect/exchange', data=body, headers={'Content-Type': 'application/json'})
    try:
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=20) as reply:
            return json.loads(reply.read(1024 * 1024))
    except urllib.error.HTTPError as err:
        raise SetupError(f'Exchange failed (HTTP {err.code}). Check the gateway and get a fresh code in the portal.') from None
    except (urllib.error.URLError, TimeoutError):
        raise SetupError('Could not reach Tollarch. Check the gateway URL and network.') from None


def snapshot(values, env):
    result = {k: digest(json_bytes(v)) for k, v in values.items()}
    if client == 'codex':
        result['tollarch.env'] = digest(env)
    return result


def read_code():
    code = os.environ.pop('TOLLARCH_CONNECT_CODE', '')
    if code:
        return code
    if input_mode != 'tty':
        return sys.stdin.readline(45).rstrip('\r\n')
    if input_mode == 'windows':
        import getpass
        return getpass.getpass('Connect code: ')
    import termios
    with open('/dev/tty', 'r') as tty:
        settings = termios.tcgetattr(tty)
        hidden = settings.copy()
        hidden[3] &= ~termios.ECHO
        termios.tcsetattr(tty, termios.TCSANOW, hidden)
        try:
            print('Connect code: ', file=sys.stderr, end='', flush=True)
            return tty.readline(45).rstrip('\r\n')
        finally:
            termios.tcsetattr(tty, termios.TCSANOW, settings)
            print(file=sys.stderr)


def validate_snippet(snippet, keep_web_search=False):
    def model_name(value):
        return isinstance(value, str) and re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._:/-]{0,254}', value)

    if client == 'claude':
        values = json.loads(snippet)['env']
        valid = (values.get('ANTHROPIC_BASE_URL') == base and model_name(values.get('ANTHROPIC_MODEL'))
                 and all(model_name(v) for k, v in values.items()
                         if k in claude_keys - {'ANTHROPIC_BASE_URL', 'ANTHROPIC_AUTH_TOKEN'}))
    else:
        _, found = toml_locations(snippet.splitlines(keepends=True))
        values = {k: match[4][1:-1] if match[4][0] == "'" else json.loads(match[4])
                  for (_, k), (_, match) in found.items()}
        valid = (values.get('base_url') == base + '/v1' and values.get('env_key') == 'TOLLARCH_API_KEY'
                 and values.get('model_provider') == 'tollarch' and values.get('wire_api') == 'responses'
                 and model_name(values.get('model')))
    if not valid:
        raise SetupError('Gateway returned unsafe client settings. No files changed; revoke the unused key in the portal.')
    if client == 'claude':
        return snippet
    # 只合并校验后的值，避免将响应里的 TOML 语法写入配置。
    return codex_toml(values['model'], keep_web_search)


def write_group(changes, before):
    written = []
    try:
        for p, data in changes.items():
            written.append(p)
            atomic(p, data)
    except BaseException:
        for p in reversed(written):
            atomic(p, before[p])
        raise


def main():
    if root.is_symlink():
        raise SetupError('The client config directory is a symlink; configure manually.')
    old = {p: read(p) for p in files + [state]}
    record = json.loads(old[state] or b'{}')
    changed = record and any(digest(old[p]) != record['written'][p.name] for p in files)
    if mode == 'restore':
        if not record or not re.fullmatch(r'\.tollarch-backup-\d+', record['suffix']):
            raise SetupError('No Tollarch backup found. Restore a saved config manually.')
        if force != 'yes' and (record.get('dirty') or changed):
            raise SetupError('Changes made after the first connect would be lost. Save them first, or rerun --restore --force to restore the original files anyway.')
        restored = {p: read(p.with_name(p.name + record['suffix'])) if record['existed'][p.name] else None for p in files}
        if any(restored[p] is None and record['existed'][p.name] for p in files):
            raise SetupError('A backup is missing. Restore a saved config manually.')
        write_group({**restored, state: None}, old)
        for p in files:
            print('Restored:', p)
        return
    merge = claude_merge if client == 'claude' else lambda raw, snippet, _: toml_merge(raw, snippet)
    _, observed, _ = merge(old[config], template, '<TOLLARCH_API_KEY>')
    if (not record and client == 'codex' and old[envfile] is not None and not key_file.fullmatch(old[envfile])
            and mode == 'apply' and force != 'yes'):
        raise SetupError('An unmanaged tollarch.env exists. Back it up or rerun with --force.')
    seen = snapshot(observed, old.get(envfile))
    if record and {k: v for k, v in seen.items() if k in record['managed'] or k not in added_later} != record['managed'] and force != 'yes':
        raise SetupError('Tollarch settings changed by hand. Save your changes or rerun with --force.')
    if mode == 'preview':
        shown = template.replace(web_search_off, '') if client == 'codex' and keeps_web_search(old[config]) else template
        print('Preview only; no files changed. Existing values are hidden because they may contain secrets.')
        print('Merge into', config)
        print(shown)
        return
    code = read_code()
    if not re.fullmatch(r'[A-Za-z0-9_-]{43}', code):
        raise SetupError('Generate a connect code in the portal and enter it when prompted.')
    response = exchange(code)
    if response.get('warnings'):
        print('Warning: use HTTPS before connecting over an untrusted network.', file=sys.stderr)
    key = response['key']
    snippet = response[client].get('snippet')
    if not snippet or not re.fullmatch(r'tla_[A-Za-z0-9_-]+', key):
        raise SetupError('No usable config returned. Check model grants and revoke the unused key in the portal.')
    bounded_search = False
    if client == 'codex':
        _, prelim_found = toml_locations(snippet.splitlines(keepends=True))
        m_entry = prelim_found.get(('', 'model'))
        chosen_id = ''
        if m_entry and m_entry[1]:
            raw_m = m_entry[1][4]
            chosen_id = raw_m[1:-1] if raw_m[0] == "'" else json.loads(raw_m)
        models_list = response.get('models')
        bounded_search = any(
            isinstance(m, dict) and m.get('id') == chosen_id and m.get('codex_web_search') is True
            for m in (models_list if isinstance(models_list, list) else [])
        )
    snippet = validate_snippet(snippet, bounded_search)
    merged, _, managed = merge(old[config], snippet, key)
    changes = {config: merged}
    if client == 'codex':
        changes[envfile] = ((key if windows else marker + 'export TOLLARCH_API_KEY=' + key) + '\n').encode()
    if any(read(p) != data for p, data in old.items()):
        raise SetupError('Config changed during setup. Revoke the unused key, then retry.')
    root.mkdir(mode=0o700, parents=True, exist_ok=True)
    if not record:
        suffix = '.tollarch-backup-' + str(time.time_ns())
        for p in files:
            if old[p] is not None:
                backup = p.with_name(p.name + suffix)
                atomic(backup, old[p])
                print('Backup:', backup)
        record = dict(suffix=suffix, existed={p.name: old[p] is not None for p in files})
    if changed:
        record['dirty'] = True
    record.update(written={p.name: digest(changes[p]) for p in files}, managed=snapshot(managed, changes.get(envfile)))
    changes[state] = json_bytes(record)
    write_group(changes, old)
    for p in files:
        print('Updated:', p)
    check_key(key)
    if client == 'claude':
        print('Verify: claude -p "hi"')
    else:
        note = ('Needs Codex 0.118 or later. If codex exec prints "failed to refresh available models", ignore it; '
                'the answer still comes.')
        if not keeps_web_search(old[config]):
            if bounded_search and not manual_web_search_disabled(old[config]):
                note += (' Native web search stays enabled; under a spending limit Tollarch caps search calls '
                         'automatically. For lower cost or cross-model failover, use POST /v1/search.')
            else:
                note += (' Web search is off unless you set web_search = "live" in ~/.codex/config.toml '
                         '(cross-protocol or unpriced search routes reject it under a spending limit; priced direct '
                         'OpenAI/DeepSeek Responses models allow it).')
        print('Note:', note)
        print('Verify: codex exec --skip-git-repo-check "hi"')


def check_key(key):
    request = urllib.request.Request(base + '/v1/models', headers={'Authorization': 'Bearer ' + key})
    try:
        with urllib.request.build_opener(NoRedirect()).open(request, timeout=10):
            print('Tollarch accepted the personal key.')
    except (urllib.error.URLError, TimeoutError):
        print('Could not verify the key with Tollarch. Check the gateway before running the client.', file=sys.stderr)


try:
    main()
except SetupError as err:
    print(err, file=sys.stderr)
    sys.exit(1)
except KeyboardInterrupt:
    sys.exit(130)
except (OSError, ValueError, AttributeError, KeyError, TypeError):
    print('Could not read or update configuration. Check file format and permissions, or configure manually.', file=sys.stderr)
    sys.exit(1)
TOLLARCH_PY
