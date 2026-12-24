#!/bin/sh
# RelayLeaf installer, upgrader, and uninstaller.
# Strict POSIX sh; supports Linux (systemd / OpenRC / binary-only) and macOS (binary-only).

set -eu

REPO="MeowSalty/relay-leaf"
APP_NAME="relay-leaf"

# Defaults (may be overridden by environment variables or CLI flags)
VERSION="${RELAY_LEAF_VERSION:-}"
MIRROR="${RELAY_LEAF_MIRROR:-}"
BIN_DIR="${RELAY_LEAF_BIN_DIR:-/usr/local/bin}"
DATA_DIR="${RELAY_LEAF_DATA_DIR:-/var/lib/relay-leaf}"
CONFIG_DIR="${RELAY_LEAF_CONFIG_DIR:-/etc/relay-leaf}"
SERVICE_USER="${RELAY_LEAF_SERVICE_USER:-relay-leaf}"
BINARY_ONLY="${RELAY_LEAF_BINARY_ONLY:-0}"
FORCE="${RELAY_LEAF_FORCE:-0}"
UNINSTALL=0
PURGE=0

TMP_DIR=""
STAGED_BIN=""
CREATED_DEFAULT_ENV=0

log_info() {
    printf '[info] %s\n' "$*"
}

log_warn() {
    printf '[warn] %s\n' "$*" >&2
}

log_err() {
    printf '[error] %s\n' "$*" >&2
}

die() {
    log_err "$*"
    exit 1
}

cleanup() {
    if [ -n "${STAGED_BIN}" ] && [ -e "${STAGED_BIN}" ]; then
        rm -f "${STAGED_BIN}"
    fi
    if [ -n "${TMP_DIR}" ] && [ -d "${TMP_DIR}" ]; then
        rm -rf "${TMP_DIR}"
    fi
}

trap cleanup EXIT INT TERM

usage() {
    cat <<'EOF'
Usage: install.sh [OPTIONS]

Install, upgrade, or uninstall RelayLeaf.

Options:
  --version <tag>        Target release tag (default: latest GitHub release).
                         Leading 'v' is added automatically for numeric versions.
  --mirror <url-prefix>  Mirror/proxy prefix prepended to GitHub download URLs
                         (e.g. https://gh-proxy.com/).
  --bin-dir <dir>        Binary install directory (default: /usr/local/bin).
  --data-dir <dir>       Data directory for SQLite DB and catalog cache
                         (default: /var/lib/relay-leaf).
  --config-dir <dir>     Configuration directory for relay-leaf.env
                         (default: /etc/relay-leaf).
  --service-user <user>  System user for the service (default: relay-leaf).
  --binary-only          Install/upgrade only the binary; skip service setup.
  --force                Force re-download even if the target version is installed.
  --uninstall            Stop and remove the service and binary (keeps data/config).
  --purge                With --uninstall, also remove config and data directories.
  -h, --help             Show this help message and exit.

Environment variables (lower precedence than CLI flags):
  RELAY_LEAF_VERSION, RELAY_LEAF_MIRROR, RELAY_LEAF_BIN_DIR,
  RELAY_LEAF_DATA_DIR, RELAY_LEAF_CONFIG_DIR, RELAY_LEAF_SERVICE_USER,
  RELAY_LEAF_BINARY_ONLY=1, RELAY_LEAF_FORCE=1
EOF
}

parse_args() {
    while [ $# -gt 0 ]; do
        case "$1" in
            --version)
                [ $# -ge 2 ] || die "--version requires a value"
                VERSION="$2"
                shift 2
                ;;
            --version=*)
                VERSION="${1#--version=}"
                shift
                ;;
            --mirror)
                [ $# -ge 2 ] || die "--mirror requires a value"
                MIRROR="$2"
                shift 2
                ;;
            --mirror=*)
                MIRROR="${1#--mirror=}"
                shift
                ;;
            --bin-dir)
                [ $# -ge 2 ] || die "--bin-dir requires a value"
                BIN_DIR="$2"
                shift 2
                ;;
            --bin-dir=*)
                BIN_DIR="${1#--bin-dir=}"
                shift
                ;;
            --data-dir)
                [ $# -ge 2 ] || die "--data-dir requires a value"
                DATA_DIR="$2"
                shift 2
                ;;
            --data-dir=*)
                DATA_DIR="${1#--data-dir=}"
                shift
                ;;
            --config-dir)
                [ $# -ge 2 ] || die "--config-dir requires a value"
                CONFIG_DIR="$2"
                shift 2
                ;;
            --config-dir=*)
                CONFIG_DIR="${1#--config-dir=}"
                shift
                ;;
            --service-user)
                [ $# -ge 2 ] || die "--service-user requires a value"
                SERVICE_USER="$2"
                shift 2
                ;;
            --service-user=*)
                SERVICE_USER="${1#--service-user=}"
                shift
                ;;
            --binary-only)
                BINARY_ONLY=1
                shift
                ;;
            --force)
                FORCE=1
                shift
                ;;
            --uninstall)
                UNINSTALL=1
                shift
                ;;
            --purge)
                PURGE=1
                shift
                ;;
            -h|--help)
                usage
                exit 0
                ;;
            *)
                die "Unknown option: $1 (use --help for usage)"
                ;;
        esac
    done

    if [ "${PURGE}" -eq 1 ] && [ "${UNINSTALL}" -ne 1 ]; then
        die "--purge can only be used together with --uninstall"
    fi
}

detect_os() {
    os_raw="$(uname -s)"
    case "${os_raw}" in
        Linux)  printf 'linux' ;;
        Darwin) printf 'darwin' ;;
        *)      die "Unsupported operating system: ${os_raw}" ;;
    esac
}

detect_arch() {
    arch_raw="$(uname -m)"
    case "${arch_raw}" in
        x86_64|amd64)  printf 'amd64' ;;
        aarch64|arm64) printf 'arm64' ;;
        *)             die "Unsupported architecture: ${arch_raw}" ;;
    esac
}

detect_service_manager() {
    if [ "${BINARY_ONLY}" = "1" ]; then
        printf 'binary-only'
        return
    fi
    if [ "$(detect_os)" != "linux" ]; then
        printf 'binary-only'
        return
    fi
    if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
        printf 'systemd'
        return
    fi
    if command -v rc-service >/dev/null 2>&1 && [ -x /sbin/openrc-run ]; then
        printf 'openrc'
        return
    fi
    printf 'binary-only'
}

require_root() {
    if [ "$(id -u)" -ne 0 ]; then
        die "This operation requires root privileges. Please re-run with sudo or as root."
    fi
}

http_get() {
    url="$1"
    out_file="$2"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL --retry 3 --retry-delay 2 -o "${out_file}" "${url}"
    elif command -v wget >/dev/null 2>&1; then
        wget -q -O "${out_file}" "${url}"
    else
        die "Neither curl nor wget is installed. Please install one and retry."
    fi
}

http_get_stdout() {
    url="$1"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL --retry 3 --retry-delay 2 "${url}"
    elif command -v wget >/dev/null 2>&1; then
        wget -q -O - "${url}"
    else
        die "Neither curl nor wget is installed. Please install one and retry."
    fi
}

sha256_file() {
    file="$1"
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "${file}" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "${file}" | awk '{print $1}'
    else
        die "Neither sha256sum nor shasum is installed. Cannot verify download integrity."
    fi
}

normalize_version() {
    raw="$1"
    case "${raw}" in
        [0-9]*) printf 'v%s' "${raw}" ;;
        *)      printf '%s' "${raw}" ;;
    esac
}

resolve_version() {
    if [ -n "${VERSION}" ]; then
        normalize_version "${VERSION}"
        return
    fi
    api_url="https://api.github.com/repos/${REPO}/releases/latest"
    api_resp="$(http_get_stdout "${api_url}")" || die "Failed to query latest release from ${api_url}"
    tag="$(printf '%s\n' "${api_resp}" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
    [ -n "${tag}" ] || die "Could not parse latest release tag from GitHub API response"
    printf '%s' "${tag}"
}

build_download_url() {
    target_url="$1"
    if [ -n "${MIRROR}" ]; then
        prefix="${MIRROR%/}"
        printf '%s/%s' "${prefix}" "${target_url}"
    else
        printf '%s' "${target_url}"
    fi
}

get_installed_version() {
    bin_path="$1"
    if [ -x "${bin_path}" ]; then
        "${bin_path}" version 2>/dev/null | awk 'NR==1 {print $2}' || true
    fi
}

install_binary() {
    version="$1"
    os="$2"
    arch="$3"
    bin_path="${BIN_DIR}/${APP_NAME}"

    installed_ver="$(get_installed_version "${bin_path}")"
    if [ -n "${installed_ver}" ] && [ "${installed_ver}" = "${version}" ] && [ "${FORCE}" != "1" ]; then
        log_info "${APP_NAME} ${version} is already installed at ${bin_path}; skipping download (use --force to reinstall)."
        return 0
    fi

    if [ -n "${installed_ver}" ]; then
        log_info "Upgrading ${APP_NAME} from ${installed_ver} to ${version}..."
    else
        log_info "Installing ${APP_NAME} ${version} (${os}/${arch})..."
    fi

    command -v tar >/dev/null 2>&1 || die "tar is required to extract release archives."

    TMP_DIR="$(mktemp -d)"
    archive_name="${APP_NAME}_${version}_${os}_${arch}.tar.gz"
    base_url="https://github.com/${REPO}/releases/download/${version}"
    archive_url="$(build_download_url "${base_url}/${archive_name}")"
    checksums_url="$(build_download_url "${base_url}/checksums.txt")"

    archive_file="${TMP_DIR}/${archive_name}"
    checksums_file="${TMP_DIR}/checksums.txt"

    log_info "Downloading ${archive_name}..."
    http_get "${archive_url}" "${archive_file}" || die "Failed to download ${archive_url}"

    log_info "Downloading checksums.txt..."
    http_get "${checksums_url}" "${checksums_file}" || die "Failed to download ${checksums_url}"

    expected_sha="$(awk -v f="${archive_name}" '$2 == f || $2 == "*" f { print $1; exit }' "${checksums_file}")"
    [ -n "${expected_sha}" ] || die "Checksum entry for ${archive_name} not found in checksums.txt"

    actual_sha="$(sha256_file "${archive_file}")"
    if [ "${actual_sha}" != "${expected_sha}" ]; then
        die "Checksum mismatch for ${archive_name}: expected ${expected_sha}, got ${actual_sha}"
    fi
    log_info "Checksum verified (${actual_sha})."

    tar -xzf "${archive_file}" -C "${TMP_DIR}" "${APP_NAME}" || die "Failed to extract ${APP_NAME} from ${archive_name}"
    [ -f "${TMP_DIR}/${APP_NAME}" ] || die "Extracted binary ${APP_NAME} not found"

    mkdir -p "${BIN_DIR}"
    STAGED_BIN="${BIN_DIR}/.${APP_NAME}.tmp.$$"
    cp "${TMP_DIR}/${APP_NAME}" "${STAGED_BIN}"
    chmod 0755 "${STAGED_BIN}"
    mv -f "${STAGED_BIN}" "${bin_path}"
    STAGED_BIN=""

    log_info "Installed binary to ${bin_path}."
}

ensure_service_user() {
    if id "${SERVICE_USER}" >/dev/null 2>&1; then
        return 0
    fi
    log_info "Creating system user '${SERVICE_USER}'..."
    if command -v useradd >/dev/null 2>&1; then
        nologin_shell="/sbin/nologin"
        if [ ! -x "${nologin_shell}" ] && [ -x /usr/sbin/nologin ]; then
            nologin_shell="/usr/sbin/nologin"
        elif [ ! -x "${nologin_shell}" ]; then
            nologin_shell="/bin/false"
        fi
        useradd --system --home-dir "${DATA_DIR}" --no-create-home --shell "${nologin_shell}" --user-group "${SERVICE_USER}"
    elif command -v adduser >/dev/null 2>&1; then
        if ! grep -q "^${SERVICE_USER}:" /etc/group 2>/dev/null; then
            addgroup -S "${SERVICE_USER}"
        fi
        adduser -S -D -H -h "${DATA_DIR}" -s /sbin/nologin -G "${SERVICE_USER}" "${SERVICE_USER}"
    else
        die "Neither useradd nor adduser found; cannot create service user '${SERVICE_USER}'."
    fi
}

ensure_directories_and_env() {
    env_file="${CONFIG_DIR}/${APP_NAME}.env"

    mkdir -p "${DATA_DIR}" "${CONFIG_DIR}"
    chown "${SERVICE_USER}:${SERVICE_USER}" "${DATA_DIR}"
    chmod 0750 "${DATA_DIR}"

    chown "root:${SERVICE_USER}" "${CONFIG_DIR}"
    chmod 0750 "${CONFIG_DIR}"

    if [ ! -f "${env_file}" ]; then
        log_info "Writing default environment file to ${env_file}..."
        cat > "${env_file}" <<EOF
# RelayLeaf environment configuration
RELAY_LEAF_LISTEN=127.0.0.1:8080
RELAY_LEAF_LOG_LEVEL=info
RELAY_LEAF_LOG_FORMAT=text

# Database configuration (default: SQLite)
# IMPORTANT: RELAY_LEAF_SQLITE_PATH and RELAY_LEAF_POSTGRES_DSN are mutually exclusive.
RELAY_LEAF_SQLITE_PATH=${DATA_DIR}/relay-leaf.db

# To switch to PostgreSQL, remove RELAY_LEAF_SQLITE_PATH above and uncomment:
# RELAY_LEAF_DB_ENGINE=postgres
# RELAY_LEAF_POSTGRES_DSN=postgres://relay_user:replace-me@127.0.0.1:5432/relay_leaf?sslmode=disable

RELAY_LEAF_CATALOG_CACHE_DIR=${DATA_DIR}/catalog
EOF
        chown root:root "${env_file}"
        chmod 0600 "${env_file}"
        CREATED_DEFAULT_ENV=1
    else
        log_info "Preserving existing environment file at ${env_file}."
    fi
}

service_is_running() {
    mgr="$1"
    case "${mgr}" in
        systemd)
            systemctl is-active --quiet "${APP_NAME}" 2>/dev/null
            ;;
        openrc)
            rc-service "${APP_NAME}" status >/dev/null 2>&1
            ;;
        *)
            return 1
            ;;
    esac
}

install_systemd_service() {
    unit_file="/etc/systemd/system/${APP_NAME}.service"
    bin_path="${BIN_DIR}/${APP_NAME}"
    env_file="${CONFIG_DIR}/${APP_NAME}.env"

    log_info "Writing systemd unit file to ${unit_file}..."
    cat > "${unit_file}" <<EOF
[Unit]
Description=RelayLeaf AI API Gateway
Documentation=https://github.com/${REPO}
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
WorkingDirectory=${DATA_DIR}
EnvironmentFile=-${env_file}
ExecStart=${bin_path} serve
Restart=on-failure
RestartSec=5s

# Security hardening
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${DATA_DIR}

[Install]
WantedBy=multi-user.target
EOF
    chmod 0644 "${unit_file}"
    systemctl daemon-reload
}

install_openrc_service() {
    init_file="/etc/init.d/${APP_NAME}"
    bin_path="${BIN_DIR}/${APP_NAME}"
    env_file="${CONFIG_DIR}/${APP_NAME}.env"

    log_info "Writing OpenRC init script to ${init_file}..."
    cat > "${init_file}" <<EOF
#!/sbin/openrc-run

name="${APP_NAME}"
description="RelayLeaf AI API Gateway"

command="${bin_path}"
command_args="serve"
command_user="${SERVICE_USER}:${SERVICE_USER}"
command_background="yes"
pidfile="/run/${APP_NAME}.pid"
directory="${DATA_DIR}"

output_log="/var/log/${APP_NAME}.log"
error_log="/var/log/${APP_NAME}.log"

env_file="${env_file}"

depend() {
    need net
    after firewall
}

start_pre() {
    checkpath -d -m 0750 -o "\${command_user}" "\${directory}"
    checkpath -f -m 0640 -o "\${command_user}" "\${output_log}"

    if [ -f "\${env_file}" ]; then
        set -a
        . "\${env_file}"
        set +a
    fi
}
EOF
    chmod 0755 "${init_file}"
}

# Use the service's database settings and working directory, including when
# the installer is run from a shell configured for another RelayLeaf instance.
admin_env='unset RELAY_LEAF_DB_ENGINE RELAY_LEAF_SQLITE_PATH RELAY_LEAF_POSTGRES_DSN; set -a; . "$1"; set +a; cd "$2"; shift 2; exec "$@"'

read_admin_status() {
    [ -f "${env_file}" ] && [ -x "${bin_path}" ] || return 1
    sh -ec "$admin_env" sh "${env_file}" "${DATA_DIR}" "${bin_path}" admin status
}

print_admin_command() {
    printf '  sudo sh -ec '\''%s'\'' sh "%s" "%s" "%s" admin %s\n' "$admin_env" "${env_file}" "${DATA_DIR}" "${bin_path}" "$1"
}

print_first_admin_steps() {
    print_admin_command 'init --username admin'
    printf '  sudo chown -R %s:%s %s\n\n' "${SERVICE_USER}" "${SERVICE_USER}" "${DATA_DIR}"
}

print_next_steps() {
    mgr="$1"
    was_running="$2"
    bin_path="${BIN_DIR}/${APP_NAME}"
    env_file="${CONFIG_DIR}/${APP_NAME}.env"
    case "${bin_path}" in
        /*) ;;
        *) bin_path="${PWD}/${bin_path}" ;;
    esac

    printf '\n'
    log_info "Installation complete."
    if [ "${mgr}" = "binary-only" ]; then
        printf '  Binary: %s\n' "${bin_path}"
        printf '  Check the database with your deployment settings:\n'
        printf '    %s admin status\n' "${bin_path}"
        printf '  Only for a new deployment, create the first admin:\n'
        printf '    %s admin init --username admin\n' "${bin_path}"
        printf '  Start the gateway:\n'
        printf '    %s serve\n' "${bin_path}"
        return
    fi

    printf '  Binary:      %s\n' "${bin_path}"
    printf '  Config:      %s\n' "${env_file}"
    printf '  Data dir:    %s\n' "${DATA_DIR}"
    printf '  Service mgr: %s\n' "${mgr}"
    printf '\n'

    # A fresh SQLite file does not exist yet. Read-only status cannot create it.
    if [ "${CREATED_DEFAULT_ENV}" -eq 1 ] && [ "${was_running}" -eq 0 ] &&
        [ -x "${bin_path}" ] && [ -f "${env_file}" ] &&
        [ ! -e "${DATA_DIR}/relay-leaf.db" ] && [ ! -L "${DATA_DIR}/relay-leaf.db" ]; then
        log_info "The new configuration points to a missing SQLite file. Only for a new deployment, create the first admin:"
        print_first_admin_steps
    else
        status_out="$(read_admin_status 2>/dev/null)" || status_out=""
        case "${status_out}" in
            initialized)
                log_info "Database status: initialized."
                ;;
            uninitialized)
                log_warn "Database is not initialized yet. Run the following to create the first admin:"
                print_first_admin_steps
                ;;
            *)
                log_warn "Could not verify database status. Check the configuration, connection and database version before proceeding:"
                print_admin_command status
                return
                ;;
        esac
    fi

    if [ "${was_running}" -eq 1 ]; then
        log_info "Service was running before upgrade and has been restarted."
    else
        printf '  Start and enable service:\n'
        if [ "${mgr}" = "systemd" ]; then
            printf '    sudo systemctl enable --now %s\n' "${APP_NAME}"
            printf '  View logs:\n'
            printf '    sudo journalctl -u %s -f\n' "${APP_NAME}"
        elif [ "${mgr}" = "openrc" ]; then
            printf '    sudo rc-update add %s default\n' "${APP_NAME}"
            printf '    sudo rc-service %s start\n' "${APP_NAME}"
            printf '  View logs:\n'
            printf '    tail -f /var/log/%s.log\n' "${APP_NAME}"
        fi
    fi
}

do_uninstall() {
    mgr="$(detect_service_manager)"
    bin_path="${BIN_DIR}/${APP_NAME}"

    if [ "${mgr}" != "binary-only" ] || [ -f "/etc/systemd/system/${APP_NAME}.service" ] || [ -f "/etc/init.d/${APP_NAME}" ]; then
        require_root
    fi

    if [ -f "/etc/systemd/system/${APP_NAME}.service" ]; then
        log_info "Stopping and removing systemd service..."
        systemctl stop "${APP_NAME}" 2>/dev/null || true
        systemctl disable "${APP_NAME}" 2>/dev/null || true
        rm -f "/etc/systemd/system/${APP_NAME}.service"
        systemctl daemon-reload 2>/dev/null || true
    fi

    if [ -f "/etc/init.d/${APP_NAME}" ]; then
        log_info "Stopping and removing OpenRC service..."
        rc-service "${APP_NAME}" stop 2>/dev/null || true
        rc-update del "${APP_NAME}" default 2>/dev/null || true
        rm -f "/etc/init.d/${APP_NAME}"
    fi

    if [ -e "${bin_path}" ]; then
        log_info "Removing binary ${bin_path}..."
        rm -f "${bin_path}"
    else
        log_info "Binary ${bin_path} not found; skipping."
    fi

    if [ "${PURGE}" -eq 1 ]; then
        require_root
        for dir in "${CONFIG_DIR}" "${DATA_DIR}"; do
            if [ -z "${dir}" ] || [ "${dir}" = "/" ]; then
                die "Refusing to purge unsafe directory: '${dir}'"
            fi
            if [ -d "${dir}" ]; then
                log_info "Removing directory ${dir}..."
                rm -rf "${dir}"
            fi
        done
        log_info "Uninstall and purge complete."
    else
        log_info "Uninstall complete. Preserved config (${CONFIG_DIR}) and data (${DATA_DIR})."
        log_info "Re-run with --uninstall --purge to remove config and data directories."
    fi
}

main() {
    parse_args "$@"

    if [ "${UNINSTALL}" -eq 1 ]; then
        do_uninstall
        exit 0
    fi

    os="$(detect_os)"
    arch="$(detect_arch)"
    mgr="$(detect_service_manager)"

    if [ "${mgr}" != "binary-only" ]; then
        require_root
    fi

    target_version="$(resolve_version)"

    was_running=0
    if [ "${mgr}" != "binary-only" ] && service_is_running "${mgr}"; then
        was_running=1
    fi

    install_binary "${target_version}" "${os}" "${arch}"

    if [ "${mgr}" = "systemd" ]; then
        ensure_service_user
        ensure_directories_and_env
        install_systemd_service
        if [ "${was_running}" -eq 1 ]; then
            log_info "Restarting ${APP_NAME} systemd service..."
            systemctl restart "${APP_NAME}"
        fi
    elif [ "${mgr}" = "openrc" ]; then
        ensure_service_user
        ensure_directories_and_env
        install_openrc_service
        if [ "${was_running}" -eq 1 ]; then
            log_info "Restarting ${APP_NAME} OpenRC service..."
            rc-service "${APP_NAME}" restart
        fi
    fi

    print_next_steps "${mgr}" "${was_running}"
}

main "$@"
