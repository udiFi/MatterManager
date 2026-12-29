# Router Matter Platform — план развития

Документ фиксирует объём работ по превращению `router-matter` в расширяемую
платформу управления Matter Hub. План основан на фактическом аудите кода и
Matter-стека (`@matter/main` 0.18.1, Node.js 20, Go 1.22+).

**Статус:** этапы 0–6 выполнены. Реализация и проверки описаны ниже; полная
спецификация API, ролей, WebSocket и формата данных — в
[docs/API.md](API.md).

## Принципы

- Обратная совместимость: существующий `config/config.json` и его поля не
  меняются и не теряются при `PUT /api/config`.
- Данные платформы (комнаты, метаданные, шаблоны, автоматизации, группы реле,
  плагины, API-ключи, журнал безопасности) хранятся отдельно в
  `data/platform.json` (атомарная запись, резервная копия, восстановление после
  повреждения).
- Каждая подсистема имеет реальную реализацию и HTTP API; невозможное на
  текущем стеке явно документируется и не имитируется.
- После каждого этапа: `gofmt`, `go vet ./...`, `go test ./...`, `node --check`
  для sidecar, пересборка `router-matter.exe`.
- Без inline-скриптов/стилей: CSP `default-src 'self'; img-src 'self' data:;
  style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors
  'none'`.

## Этапы

### Этап 0. Аудит и план — выполнен

- Изучены Go daemon, web API/UI, sidecar и API `@matter/main` 0.18.1.
- Зафиксированы ограничения Matter-стека:
  - Мост: типы `temperature`, `humidity`, `pressure`, `illuminance`,
    `contact`, `switch`, `outlet`, `number`. `number` публикуется по единице
    измерения (температура, влажность, давление, освещённость, мощность,
    напряжение, ток, частота, энергия, поток); отсутствующая или
    неподдерживаемая единица честно попадает в `skipped` с причиной.
  - Контроллер: `ServerNode.peers` (`commission`, `discover`, `ClientNode`,
    `decommission`) доступен в 0.18.1; BLE/Thread-транспорты на роутере без
    адаптеров недоступны, работа идёт через IP/mDNS и PASE/CASE.
  - `AggregatorEndpoint` поддерживает динамическое добавление/удаление
    endpoint-ов (`aggregator.add`, `endpoint.delete`).

### Этап 1. Хранилище платформы, безопасность и каркас API — выполнен

- `internal/platform`: `data/platform.json` (версия, комнаты, метаданные
  устройств, шаблоны, автоматизации, группы реле, плагины, API-ключи, журнал
  безопасности), атомарная запись, `.bak`, восстановление.
- Security Manager: роли `admin` / `operator` / `viewer`, API-ключи
  (`rmk_...`, хранится только SHA-256), журнал событий безопасности (до 500
  записей), ограничение прав на изменяющие маршруты. Мастер-токен, парольная
  сессия и режим `none` дают роль `admin`.
- Каркас `/api/platform/*`, подсчёт состояния подсистем для обзора.

### Этап 2. HTTP Engine — выполнен

- `internal/httpengine`: методы GET/POST/PUT/PATCH/DELETE, Basic/Bearer/
  произвольные заголовки, таймауты, повторы с задержкой, ограничение размера
  ответа, JSON-декодирование, статистика, независимые очереди заданий.
- Перевод `internal/devices` на HTTP Engine без изменения поведения.
- API: выполнение запроса, статистика, очередь/задания.

### Этап 3. Device Manager, Sensor Engine, Relay Engine — выполнен

- Device Manager: CRUD устройств через API (валидация и сохранение в
  `config.json`), комнаты, метаданные (драйвер, теги, заметки), шаблоны
  устройств (встроенные + пользовательские).
- Sensor Engine: реестр сенсоров, редактирование калибровки (scale/offset/
  min/max/точность/единица) с перезагрузкой устройств, история с диапазоном,
  прореживанием и агрегатами.
- Relay Engine: реестр реле/розеток, set/toggle через Device Manager, группы
  реле с атомарным отчётом по каждому участнику.

### Этап 4. Automation Engine, Network Manager, Diagnostics, Backup Manager, Plugin System — выполнен

- Automation Engine: триггеры по условиям состояния (с `forMs` и cooldown) и
  расписанию (`everySec` до 7 суток, ежедневное `HH:MM` + дни недели), шаги
  `action`, `http`, `set`; ручной запуск, история запусков, события SSE.
- Network Manager: интерфейсы (stdlib), маршруты/соседи (системные `ip`/`route`/
  `arp` с честным сырым выводом при отсутствии команды), DNS, ping.
- Diagnostics: health-проверки, системные сведения, самотест, журналы, отчёт.
- Backup Manager: создание `tar.gz` (`config/config.json`,
  `platform/platform.json` + `manifest.json` с SHA-256), список, скачивание,
  импорт, проверка и атомарное восстановление с `*.pre-restore-<unixSec>`,
  ротация последних 10 автоматических копий.
- Plugin System: внешние процессы с JSON на stdin/stdout, таймаут
  100…120000 мс, окружение `env`, статистика и история; CRUD и вызов.
  Вывод ограничен 64 КиБ, `env` маскируется для не-`admin`.

### Этап 5. Matter Core, Matter Bridge, Matter Controller — выполнен

- Sidecar: динамический reconcile endpoint-ов/кнопок без перезапуска процесса,
  расширенный `/status` (Descriptor/clusters, reachable, список узлов
  контроллера), локальный control API на `127.0.0.1:<RM_CONTROL_PORT>`.
- `matter.Manager`: перезапуск только при изменении параметров процесса;
  проксирование control API, `ErrNotRunning` → `503`, ошибка sidecar → `502`.
- Matter Controller: discovery, commission (passcode+discriminator или
  pairing code), список узлов, decommission (штатный и принудительный,
  `timeoutMs`) через `ServerNode.peers`.
- `number`-сенсоры: маппинг `unit` → кластер Matter (температура, влажность,
  давление, освещённость, мощность/напряжение/ток/частота, энергия, поток),
  кастомные endpoint-ы `ElectricalSensor` (device type 1296) и `FlowSensor`,
  пересчёт единиц и диапазонов, BigInt для накопленной энергии; неподдерживаемые
  единицы пропускаются с перечнем допустимых.

### Этап 6. REST/WebSocket API и UI платформы — выполнен

- WebSocket `/api/ws`: RFC 6455 (stdlib), аутентификация, события хаба
  `state/log/audit/trigger/matter/platform/automation/plugin`, команды
  `ping`/`state`/`topics`, шаблоны тем `*`/`**`, лимит сообщения 1 МиБ.
- Веб-панель: меню из 8 разделов (Обзор, Устройства, Реле и действия,
  Автоматизация, Состояние, Интеграции, Инструменты, Настройки) с
  хост-подвкладками; `platform.js`/`platform.css` работают и как встроенные
  секции (`RMPlatform.renderEmbedded`/`activateEmbedded`), и отдельной вкладкой.
  Новая компактная главная (интернет / состояние роутера / проблемы, службы,
  ресурсы, WAN-трафик), перенос температуры/питания/истории в «Инструменты →
  Диагностика»; полный UI RBAC-гейтинг по ролям.
- Токен-режим входа в веб-панели (`sessionStorage["rm-auth-token"]`,
  `X-Auth-Token`, `?token=` для SSE/WebSocket).
- Документация API и конфигурации (`docs/API.md`), обновление README.

## Сводка API

Все маршруты `/api/platform/*` требуют аутентификации; чтение доступно
`viewer+`, изменения — `operator+`, административные операции — только
`admin`.

- `viewer+`: обзор, журнал безопасности, устройства/комнаты/шаблоны (GET),
  сенсоры и история, реле и группы (GET), автоматизации и история запусков,
  HTTP stats/jobs (GET), network, diagnostics (`health`, `system`, `logs`,
  `report`), список бэкапов, список плагинов (env маскируется), Matter
  `status` и `controller/nodes`, WebSocket.
- `operator+`: CRUD устройств/комнат/шаблонов и создание устройства из
  шаблона, `PATCH` метаданных и сенсоров, `set`/`toggle` реле, CRUD и запуск
  автоматизаций, группы реле и `switch`, `POST http/request` и `http/jobs`,
  `diagnostics/selftest`, `matter/controller/{discover,commission,decommission}`.
- `admin`: `GET/POST/DELETE /api/platform/api-keys*`, создание/импорт/
  скачивание/восстановление/удаление бэкапов, `GET/POST/PUT/DELETE
  /api/platform/plugins*`, вызов плагина и история вызовов, детали плагина.

Основные маршруты:

- `GET /api/platform/overview`
- Безопасность: `GET/POST /api/platform/api-keys`,
  `DELETE /api/platform/api-keys/{id}`, `GET /api/platform/security/events`
- HTTP: `POST /api/platform/http/request`, `GET /api/platform/http/stats`,
  `GET/POST /api/platform/http/jobs`, `GET /api/platform/http/jobs/{id}`
- Устройства: `GET/POST /api/platform/devices`,
  `GET/PUT/DELETE /api/platform/devices/{id}`,
  `PATCH /api/platform/devices/{id}/meta`, комнаты и шаблоны.
- Сенсоры: `GET /api/platform/sensors`,
  `PATCH /api/platform/sensors/{device}/{sensor}`,
  `GET /api/platform/sensors/history?topic=...&since=...&until=...&maxPoints=...`
- Реле: `GET /api/platform/relays`,
  `POST /api/platform/relays/{device}/{control}/set|toggle`,
  группы реле `/api/platform/relay-groups`.
- Автоматизации: CRUD `/api/platform/automations`,
  `POST .../{id}/run`, `GET /api/platform/automations/runs`.
- Сеть: `/api/platform/network/{interfaces,routes,neighbors,dns,ping}`.
- Диагностика: `/api/platform/diagnostics/{health,system,selftest,logs,report}`.
- Резервные копии: `GET/POST /api/platform/backups`,
  `.../{name}/download`, `.../import`, `.../{name}/restore`,
  `DELETE .../{name}`.
- Плагины: CRUD `/api/platform/plugins`,
  `POST /api/platform/plugins/{id}/invoke`,
  `GET /api/platform/plugins/history`.
- Matter: `GET /api/platform/matter/status`,
  `GET /api/platform/matter/controller/nodes`,
  `POST /api/platform/matter/controller/{discover,commission,decommission}`.
- WebSocket: `GET /api/ws?token=...`, `X-API-Key` или cookie сессии.

## Ключевые ограничения и правила

- API-ключи `rmk_...` принимаются только platform-слоем (`X-API-Key`,
  `Authorization: Bearer rmk_...`, `?api_key=`, `?token=rmk_...`);
  `X-Auth-Token: rmk_...` не принимается. Обычные `/api/*` работают с
  мастер-токеном, парольной сессией или `none`.
- Backup: архив ≤ 16 МиБ, файл ≤ 4 МиБ, распакованный объём ≤ 16 МиБ; записи
  только `manifest.json`, `config/config.json`, `platform/platform.json`.
- Plugins: `timeoutMs` 100…120000 (0 → 10000), stdout/stderr ≤ 64 КиБ,
  `command` — строка (shell) или JSON-массив argv, `env` — `KEY=VALUE`.
- WS: сообщение ≤ 1 МиБ, бинарные фреймы закрываются кодом `1003`, нарушения
  протокола — `1002`, ping каждые 30 с, ожидание pong 90 с.
- Matter: `number`-сенсоры публикуются по `unit` (неподдерживаемые единицы и
  отсутствие `unit` — в `skipped` с причиной); BLE/Thread-транспорты
  контроллера недоступны и не имитируются; работа идёт через IP/mDNS и
  PASE/CASE. Sidecar требует Node.js 20+ и `npm install --omit=dev`.
- Внешние процессы плагинов и действий выполняются с правами демона.

## Результаты проверок

- Модульные тесты Go (`go test ./... -count=1`), `go vet ./...`, `gofmt -l
  internal cmd` — успешно, форматирование чистое.
- `node --check` для `matter-sidecar/index.js`, `internal/web/public/platform.js`,
  `app.js`, `theme.js` — успешно.
- UI-smoke (admin, реальный браузер через headless Chrome/CDP, CSP без inline):
  `RESULT ok=115 failed=0` (главная с фикстурами WAN/клиенты/uptime/CPU/RAM/
  трафик и перегревом 82.4 °C, 8 вкладок и подвкладки, маршрутизация
  `[data-pfs]`, карточка температуры в «Диагностике»).
- Token/API smoke (token-login, мастер-токен, API-ключи viewer/operator/admin,
  отзыв, RBAC `403`/`503`, маскировка `env`, invoke/history плагина, бэкап,
  журнал безопасности, WS `hello`/`ping`/`topics`/`state`):
  `API RESULT ok=139 failed=0`.
- Token/RBAC UI smoke (token-режим входа, новая главная во всех ролях,
  встроенные секции платформы, роли `viewer`/`operator`/`admin`, формы и вызов
  плагина, WS-пульт, logout): `RESULT ok=165 failed=0`.
- После правок `public` пересобран `router-matter.exe` (`0.1.0`), а также
  обновлены все 10 кросс-бинарников `dist/router-matter-linux-*` и
  `dist/SHA256SUMS`; реальные `config/config.json` и `data/` при проверках не
  изменялись.
