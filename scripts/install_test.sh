#!/bin/sh
# Exercise the installer's final instructions without downloads, root or services.
set -eu

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
installer="$(dirname "$0")/install.sh"
# Load definitions in a subshell to isolate the installer's cleanup trap.
[ "$(tail -n 1 "$installer")" = 'main "$@"' ]
sed '$d' "$installer" > "$work/functions.sh"
(
    . "$work/functions.sh"
    DATA_DIR="$work/data"
    CONFIG_DIR="$work/config"
    BIN_DIR="$work/bin"
    chown() { :; }
    mkdir "$BIN_DIR"
    cat > "$BIN_DIR/relay-leaf" <<'EOF'
#!/bin/sh
set -eu
[ "$*" = "admin status" ]
[ "$PWD" = "$TEST_DATA_DIR" ]
case "$TEST_ENGINE" in
    sqlite)
        [ -z "${RELAY_LEAF_DB_ENGINE:-}" ] && [ -z "${RELAY_LEAF_POSTGRES_DSN:-}" ] || exit 1
        [ "$RELAY_LEAF_SQLITE_PATH" = "$TEST_SQLITE_PATH" ]
        ;;
    postgres)
        [ "$RELAY_LEAF_DB_ENGINE" = postgres ]
        [ "$RELAY_LEAF_POSTGRES_DSN" = postgres://example.invalid/relay ]
        [ -z "${RELAY_LEAF_SQLITE_PATH:-}" ]
        ;;
esac
printf '%s\n' "$TEST_OUTPUT"
exit "$TEST_EXIT"
EOF
    chmod +x "$BIN_DIR/relay-leaf"
    export TEST_ENGINE=sqlite TEST_DATA_DIR="$DATA_DIR" TEST_SQLITE_PATH="$DATA_DIR/relay-leaf.db"
    # These settings belong to the calling shell, not the installed service.
    export RELAY_LEAF_DB_ENGINE=postgres RELAY_LEAF_POSTGRES_DSN=other RELAY_LEAF_SQLITE_PATH=other.db
    export TEST_OUTPUT TEST_EXIT
    TEST_OUTPUT=uninitialized
    TEST_EXIT=1

    check_steps() {
        output="$(print_next_steps "$1" "$2" 2>&1)"
        case "$output" in
            *"$3"*) ;;
            *) printf 'Expected "%s" in:\n%s\n' "$3" "$output" >&2; exit 1 ;;
        esac
        case "$output" in
            *"Could not verify"*)
                case "$output" in
                    *"admin status"*) ;;
                    *) exit 1 ;;
                esac
                case "$output" in
                    *"admin init"*|*"not initialized"*|*"Start and enable"*|*"has been restarted"*) exit 1 ;;
                esac
                ;;
            *"Database status: initialized."*)
                case "$output" in *"admin init"*) exit 1 ;; esac
                ;;
        esac
    }

    ensure_directories_and_env
    check_steps systemd 0 'Only for a new deployment'
    [ ! -e "$DATA_DIR/relay-leaf.db" ]
    check_steps systemd 1 'Could not verify'
    CREATED_DEFAULT_ENV=0
    check_steps systemd 0 'Could not verify'
    TEST_EXIT=0
    check_steps openrc 0 'admin init --username admin'
    TEST_OUTPUT=initialized
    check_steps systemd 1 'Database status: initialized.'
    TEST_SQLITE_PATH=relay-leaf.db
    printf 'RELAY_LEAF_SQLITE_PATH=relay-leaf.db\n' > "$CONFIG_DIR/relay-leaf.env"
    check_steps systemd 0 'Database status: initialized.'
    TEST_ENGINE=postgres
    printf 'RELAY_LEAF_DB_ENGINE=postgres\nRELAY_LEAF_POSTGRES_DSN=postgres://example.invalid/relay\n' > "$CONFIG_DIR/relay-leaf.env"
    check_steps systemd 1 'Database status: initialized.'
    TEST_OUTPUT=uninitialized
    check_steps openrc 0 'admin init --username admin'
    TEST_EXIT=1
    check_steps systemd 1 'Could not verify'
    TEST_OUTPUT=initialized
    check_steps systemd 1 'Could not verify'
    TEST_EXIT=0
    TEST_OUTPUT='initialized
unexpected'
    check_steps systemd 0 'Could not verify'
    TEST_OUTPUT=unexpected
    check_steps openrc 0 'Could not verify'
    TEST_OUTPUT=''
    check_steps systemd 0 'Could not verify'
    TEST_OUTPUT=initialized
    printf 'false\n' >> "$CONFIG_DIR/relay-leaf.env"
    check_steps systemd 0 'Could not verify'
    CONFIG_DIR="$work/missing"
    check_steps openrc 0 'Could not verify'
    check_steps binary-only 0 'Only for a new deployment'
)
printf 'Installer status checks passed.\n'
