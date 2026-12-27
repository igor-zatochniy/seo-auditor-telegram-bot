#!/usr/bin/env bash
# Керування ботом на сервері: ./bot.sh [start|update|check|status|logs|backup|restore FILE|stop]
set -euo pipefail
cd "$(dirname "$0")"

say() { printf '\n%s\n' "$*"; }
die() { printf '\nПомилка: %s\n' "$*" >&2; exit 1; }
secret() { openssl rand -hex 32; }
setting() { sed -n "s/^$1=//p" .env | tail -1; }

need_docker() {
    if ! command -v docker >/dev/null; then
        [ "$(id -u)" = 0 ] || die "потрібен Docker. Запустіть цей файл від root, і він встановить його сам."
        say "Встановлюю Docker з офіційного сайту…"
        curl -fsSL https://get.docker.com | sh
    fi
    docker compose version >/dev/null 2>&1 || die "потрібен Docker Compose v2: https://docs.docker.com/compose/install/linux/"
    docker info >/dev/null 2>&1 || die "Docker не відповідає. Запустіть цей файл від root або додайте себе до групи docker."
}

# telegram METHOD — запит від імені бота. Токен іде через stdin, щоб його не було видно в списку процесів.
telegram() { printf 'url = "https://api.telegram.org/bot%s/%s"\n' "$TOKEN" "$1" | curl -sS --max-time 20 -K -; }

username() { telegram getMe | sed -n 's/.*"username":"\([^"]*\)".*/\1/p'; }

create_settings() {
    command -v openssl >/dev/null || die "потрібен openssl: apt-get install -y openssl"
    say "Створіть бота в @BotFather командою /newbot і вставте сюди його токен. На екрані токен не з'явиться."
    local name=""
    while [ -z "$name" ]; do
        printf 'Токен: '
        read -rs TOKEN
        echo
        [[ "$TOKEN" =~ ^[0-9]+:[A-Za-z0-9_-]{30,}$ ]] || { echo "Це не схоже на токен. Він має вигляд 1234567890:AA…"; continue; }
        name=$(username) || true
        [ -n "$name" ] || echo "Telegram не прийняв цей токен. Скопіюйте його з BotFather ще раз."
    done
    say "Бот @$name знайдено."
    printf 'Ваш нікнейм у Telegram: він стоятиме у звітах PDF, щоб вам могли написати (Enter, щоб обійтися без нього): '
    read -r contact
    contact=${contact#@}
    [[ -z "$contact" || "$contact" =~ ^[A-Za-z0-9_]{4,32}$ ]] || die "нікнейм складається з латинських літер, цифр і _"
    (
        umask 077
        sed -e "s|^TELEGRAM_BOT_TOKEN=.*|TELEGRAM_BOT_TOKEN=$TOKEN|" \
            -e "s|^OWNER_CODE=.*|OWNER_CODE=$(openssl rand -hex 16)|" \
            -e "s|^AUDITOR_TOKEN=.*|AUDITOR_TOKEN=$(secret)|" \
            -e "s|^AUDITOR_FINGERPRINT_KEY=.*|AUDITOR_FINGERPRINT_KEY=$(secret)|" \
            -e "s|^AUDITOR_DB_PASSWORD=.*|AUDITOR_DB_PASSWORD=$(secret)|" \
            -e "s|^BOT_DB_PASSWORD=.*|BOT_DB_PASSWORD=$(secret)|" \
            -e "s|^CONTACT_URL=.*|CONTACT_URL=${contact:+https://t.me/$contact}|" .env.example >.env.new
    )
    mv .env.new .env
}

check_memory() {
    local free_mb
    free_mb=$(awk '/^(MemAvailable|SwapFree):/ { total += $2 } END { print int(total / 1024) }' /proc/meminfo)
    [ "$free_mb" -ge 2000 ] || say "Увага: вільно лише ${free_mb} МБ пам'яті разом із підкачкою, а боту з SEO Auditor потрібно близько 2 ГБ. Додайте підкачку, як описано в docs/server.md."
}

# Щоденна копія бази. Без systemd або без прав root копії можна робити вручну: ./bot.sh backup
plan_backups() {
    if [ "$(id -u)" != 0 ] || [ ! -d /run/systemd/system ]; then return 0; fi
    cat >/etc/systemd/system/seo-auditor-bot-backup.service <<UNIT
[Unit]
Description=SEO Auditor bot database backup
After=docker.service

[Service]
Type=oneshot
ExecStart="$PWD/bot.sh" backup
UNIT
    cat >/etc/systemd/system/seo-auditor-bot-backup.timer <<UNIT
[Unit]
Description=Daily SEO Auditor bot database backup

[Timer]
OnCalendar=*-*-* 03:40:00
Persistent=true

[Install]
WantedBy=timers.target
UNIT
    systemctl daemon-reload
    systemctl enable --quiet --now seo-auditor-bot-backup.timer
}

launch() {
    say "Збираю й запускаю. Перший раз це триває 5–15 хвилин."
    docker compose up -d --build --remove-orphans --wait --wait-timeout 300 || {
        docker compose ps
        die "не все запустилося. Журнал: ./bot.sh logs"
    }
}

start() {
    need_docker
    [ -f .env ] || create_settings
    check_memory
    launch
    plan_backups
    TOKEN=$(setting TELEGRAM_BOT_TOKEN)
    say "Готово. Відкрийте це посилання, щоб стати власником бота. Воно діє один раз:"
    echo "https://t.me/$(username)?start=owner-$(setting OWNER_CODE)"
}

backup() {
    mkdir -p backups
    chmod 700 backups
    local file
    file="backups/bot-$(date +%Y-%m-%d-%H%M).sql.gz"
    docker compose exec -T postgres pg_dump -U auditor --clean --if-exists --no-owner --role=bot bot | gzip >"$file.part"
    mv "$file.part" "$file"
    # Зберігаємо 14 останніх копій.
    find backups -name 'bot-*.sql.gz' | sort -r | tail -n +15 | xargs -r rm --
    say "Копія: $file"
}

restore() {
    [ -f "${1:-}" ] || die "вкажіть файл копії: ./bot.sh restore backups/bot-….sql.gz"
    docker compose stop bot
    gunzip -c "$1" | docker compose exec -T postgres psql -q -v ON_ERROR_STOP=1 -U auditor -d bot -c 'SET ROLE bot' -f - >/dev/null
    docker compose start bot
    say "Відновлено з $1"
}

case "${1:-start}" in
    start) start ;;
    update)
        need_docker
        [ -f .env ] || die "бот ще не встановлено: ./bot.sh"
        backup
        git pull --ff-only
        launch
        docker image prune -f >/dev/null
        say "Оновлено."
        ;;
    check) docker compose run --rm --no-deps bot check ;;
    status) docker compose ps ;;
    logs) docker compose logs --tail 200 -f bot auditor ;;
    backup) backup ;;
    restore) restore "${2:-}" ;;
    stop) docker compose down ;;
    *) die "невідома команда «$1». Є: start, update, check, status, logs, backup, restore, stop" ;;
esac
