# Router Matter Platform API

Документ описывает платформенный слой `router-matter`: аутентификацию, роли,
REST API `/api/platform/*`, WebSocket `/api/ws`, формат `data/platform.json`,
резервные копии, плагины, автоматизации, прокси Matter Controller и
переменные окружения.

Базовый адрес по умолчанию — `http://<host>:8787` (порт задаётся
`web.port` в `config/config.json`). Все ответы, кроме скачивания резервной
копии и отчёта диагностики, — JSON в UTF-8. Ошибки возвращаются в виде
`{"error":"..."}`. Тело JSON-запросов ограничено 4 МиБ. Время — Unix-время в
миллисекундах, если явно не указано иное.

## Содержание

- [Аутентификация и роли](#аутентификация-и-роли)
- [Обзор и безопасность](#обзор-и-безопасность)
- [HTTP Engine](#http-engine)
- [Устройства, комнаты и шаблоны](#устройства-комнаты-и-шаблоны)
- [Sensor Engine](#sensor-engine)
- [Relay Engine](#relay-engine)
- [Automation Engine](#automation-engine)
- [Network Manager](#network-manager)
- [Diagnostics](#diagnostics)
- [Backup Manager](#backup-manager)
- [Plugin System](#plugin-system)
- [Matter Core, Bridge и Controller](#matter-core-bridge-и-controller)
- [WebSocket `/api/ws`](#websocket-apiws)
- [Хранилище `data/platform.json`](#хранилище-dataplatformjson)
- [Переменные окружения](#переменные-окружения)
- [Примеры curl](#примеры-curl)
- [Веб-панель: навигация и источники данных](#веб-панель-навигация-и-источники-данных)
- [Ограничения и совместимость](#ограничения-и-совместимость)

## Аутентификация и роли

### Режимы входа

Режим задаётся в `web.auth.mode`:

| Режим | Вход | Кто получает доступ к platform API |
| --- | --- | --- |
| `password` | `POST /api/login` с `username`/`password` или cookie `rm_session` | администратор (сессия) |
| `token` | мастер-токен `web.auth.token` в заголовке или query, либо `POST /api/login` с `{"token":"..."}` | администратор (мастер-токен) |
| `none` | без входа | анонимный администратор |

Служебные маршруты входа:

- `GET /api/health` — доступен без аутентификации.
- `GET /api/session` — состояние входа, режим, `passwordSet`, `setupRequired`.
- `POST /api/login` — вход (проверка same-origin). В режиме `none` возвращает
  `{ok:true, mode:"none"}`; в режиме `token` принимает `{"token":"..."}` и
  возвращает `{ok:true, token}`; в режиме `password` принимает
  `{"username":"...","password":"..."}`, возвращает `{ok:true, user}` и ставит
  cookie `rm_session` (`HttpOnly`, `SameSite=Lax`, срок 12 часов, `Secure` при
  HTTPS или `X-Forwarded-Proto: https`). Пароли хранятся как PBKDF2-HMAC-SHA256
  (`pbkdf2-sha256$<iter>$<salt>$<hash>`, 210 000 итераций, случайная
  16-байтовая соль); хеши с меньшим числом итераций принимаются и
  автоматически перехешируются при успешном входе. Неудачные попытки
  ограничиваются по IP: 12 попыток за 5 минут, далее `429`. События
  `login_success`, `login_failed`, `login_rate_limited` пишутся в журнал
  безопасности.
- `POST /api/setup` — создать первого администратора, пока `passwordHash` пуст
  (только в режиме `password`, с проверкой same-origin). Событие `admin_created`.
- `POST /api/logout` — удаляет серверную сессию из cookie и очищает cookie
  (проверка same-origin).
- `POST /api/password` — смена пароля (текущий пароль или мастер-токен, проверка
  same-origin). После успешной смены все сессии отзываются, а текущая
  браузерная сессия получает новую cookie; событие `password_changed`.
- Сессия создаётся из 256 случайных бит, живёт 12 часов, количество активных
  сессий ограничено 64 (самая старая вытесняется).

### Мастер-токен и API-ключи

Мастер-токен (`web.auth.token`) — административный секрет. Он извлекается
функцией `extractToken` в таком порядке:

1. `Authorization: Bearer <token>`
2. `X-Auth-Token: <token>`
3. `?token=<token>`

API-ключи платформы (`rmk_...`) принимаются **только** platform-слоем
(`/api/platform/*` и `/api/ws`) и извлекаются в таком порядке:

1. `X-API-Key: rmk_...`
2. `Authorization: Bearer rmk_...`
3. `?api_key=rmk_...`
4. `?token=rmk_...`

Заголовок `X-Auth-Token: rmk_...` как API-ключ **не принимается**. API-ключи
также не принимаются обычными маршрутами `/api/*` (`protect`/`tokenOnly`):
там действуют мастер-токен, сессия в режиме `password` или режим `none`.
Маршруты `/api/bridge/*` (`tokenOnly`) принимают только мастер-токен.

При создании ключ генерируется как `rmk_` + 32 случайных байта в base64url.
В `platform.json` хранится только SHA-256 хеш ключа; открытый ключ
показывается один раз в ответе на создание. При проверке перебираются
неотозванные и неистёкшие ключи, сравнение хешей — constant-time.
`lastUsedAt` обновляется не чаще одного раза в 60 секунд. Неизвестный,
отозванный или истёкший ключ даёт `401` и запись `api_key_rejected` в журнале
безопасности.

Порядок определения вызывающего в `platformActorFor`:

1. Мастер-токен → `{"name":"token","role":"admin","via":"token"}`.
2. API-ключ → `{"name":"key:<id>","role":"<роль ключа>","via":"api-key"}`.
3. Cookie `rm_session` (только режим `password`) → администратор,
   `"via":"session"`.
4. Режим `none` → `{"name":"anonymous","role":"admin","via":"none"}`.
5. Иначе — `401 authentication required`.

Если в запросе есть API-ключ, он имеет приоритет над cookie: неверный ключ
не откатывается к сессии.

### Роли (RBAC)

| Роль | Ранг | Доступ |
| --- | --- | --- |
| `viewer` | 1 | чтение состояния всех подсистем, история, диагностика, журнал безопасности, WebSocket |
| `operator` | 2 | всё, что может `viewer`, плюс изменение конфигурации устройств/комнат/шаблонов/сенсоров, управление реле и группами, автоматизациями, HTTP-запросами, self-test и операции Matter Controller |
| `admin` | 3 | всё, включая API-ключи, резервные копии (создание/импорт/скачивание/восстановление/удаление) и все операции плагинов |

Проверка роли выполняется в обёртке `platform(minRole, handler)`:

- неаутентифицированный запрос → `401 {"error":"authentication required"}`;
- нехватка роли → `403 {"error":"insufficient role: <роль> required"}` и
  событие `access_denied` в журнале безопасности;
- для не-GET/HEAD запросов требуется same-origin (см. ниже), иначе
  `403 {"error":"cross-origin request rejected"}`.

### CSRF / same-origin

`sameOrigin` считает запрос допустимым, если выполнено любое условие:

- `X-Requested-With: router-matter` (панель ставит его на свои fetch-запросы;
  браузер не может добавить его cross-origin без CORS-preflight);
- заголовок `Origin` отсутствует (curl, скрипты с токеном);
- `Origin` корректно разбирается как `http(s)://host[:port]` (без пути,
  query, fragment и userinfo), его хост и порт совпадают с `Host` (порт по
  умолчанию 80/443 учитывается), а схема — с реальной схемой запроса, если она
  известна (`TLS` или `X-Forwarded-Proto`).

Проверка применяется к не-GET/HEAD запросам platform API, защищённых
маршрутов `/api/*`, `POST /api/login`, `/api/setup`, `/api/logout`,
`/api/password` и к WebSocket-апгрейду при наличии `Origin`.

### Сводная матрица маршрутов

| Раздел | `viewer` | `operator` | `admin` |
| --- | --- | --- | --- |
| `/api/ws`, `/api/platform/overview`, `/api/platform/security/events` | ✔ | ✔ | ✔ |
| `/api/platform/api-keys*` | — | — | ✔ |
| `/api/platform/http/stats`, `/http/jobs`, `/http/jobs/{id}` | ✔ | ✔ | ✔ |
| `POST /api/platform/http/request`, `POST /api/platform/http/jobs` | — | ✔ | ✔ |
| `GET /api/platform/devices*`, `/rooms`, `/templates` | ✔ | ✔ | ✔ |
| `POST/PUT/DELETE` устройств, комнат, шаблонов; `PATCH .../meta`; `POST .../templates/{id}/devices` | — | ✔ | ✔ |
| `GET /api/platform/sensors`, `/sensors/history` | ✔ | ✔ | ✔ |
| `PATCH /api/platform/sensors/{device}/{sensor}` | — | ✔ | ✔ |
| `GET /api/platform/relays`, `/relay-groups` | ✔ | ✔ | ✔ |
| `POST .../relays/.../set|toggle`, `POST/PUT/DELETE /relay-groups*`, `POST .../switch` | — | ✔ | ✔ |
| `GET /api/platform/automations`, `/automations/runs` | ✔ | ✔ | ✔ |
| `POST/PUT/DELETE /api/platform/automations*`, `POST .../run` | — | ✔ | ✔ |
| `GET /api/platform/network/{interfaces,routes,neighbors,dns,ping}` | ✔ | ✔ | ✔ |
| `GET /api/platform/diagnostics/{health,system,logs,report}` | ✔ | ✔ | ✔ |
| `GET /api/platform/diagnostics/selftest` | — | ✔ | ✔ |
| `GET /api/platform/backups` | ✔ | ✔ | ✔ |
| `PUT /api/platform/backups/settings` | — | — | ✔ |
| `POST /api/platform/backups`, `.../import`, `GET .../download`, `POST .../restore`, `DELETE .../{name}` | — | — | ✔ |
| `GET /api/platform/plugins` | ✔ (env маскируется) | ✔ (env маскируется) | ✔ |
| `GET /api/platform/plugins/history`, `/plugins/{id}`, CRUD плагинов, `POST .../invoke` | — | — | ✔ |
| `GET /api/platform/matter/status`, `/matter/controller/nodes` | ✔ | ✔ | ✔ |
| `POST /api/platform/matter/controller/{discover,commission,decommission}` | — | ✔ | ✔ |

## Обзор и безопасность

### `GET /api/platform/overview` — viewer

Сводка состояния всех подсистем. Ответ:

```json
{
  "version": "0.1.0",
  "uptimeSec": 123,
  "time": 1797856725854,
  "configPath": "T:\\...\\config\\config.json",
  "platformPath": "T:\\...\\data\\platform.json",
  "actor": {"name": "token", "role": "admin", "via": "token"},
  "counts": {
    "devices": 3, "endpoints": 5, "buttons": 1, "actions": 4, "filters": 1,
    "rooms": 2, "templates": 1, "automations": 1, "plugins": 1,
    "apiKeys": 2, "relayGroups": 1, "sensors": 6, "relays": 2, "backups": 1
  },
  "matter": {
    "enabled": true, "mode": "sidecar", "state": "running",
    "running": true, "commissioned": false, "controllerNodes": 0
  },
  "subsystems": [
    {"id": "platform", "name": "Platform storage", "status": "ok", "detail": "data/platform.json"}
  ],
  "warnings": []
}
```

`subsystems` содержит 14 элементов (`platform`, `security`, `matter-core`,
`matter-bridge`, `matter-controller`, `devices`, `sensors`, `relays`,
`automation`, `http`, `network`, `diagnostics`, `backup`, `plugins`) со
статусами `ok`/`degraded`/`error`/`disabled` и человекочитаемой детализацией.
`warnings` объединяет предупреждения валидации конфигурации и хранилища
платформы.

### `GET /api/platform/security/events` — viewer

Параметры: `limit` (1..500, по умолчанию 100). События возвращаются от новых
к старым. Ответ: `{"events":[...],"total":N,"maxSize":500}`.
`SecurityEvent`: `{ts, kind, actor?, remote?, detail?, ok}`. В журнале
хранится не более 500 событий (`MaxSecurityEvents`).

Типовые `kind`: `api_key_created`, `api_key_revoked`, `api_key_rejected`,
`access_denied`, `device_created`, `device_updated`, `device_deleted`,
`sensor_updated`, `relay_switched`, `backup_created`, `backup_imported`,
`backup_restored`, `backup_restore_failed`, `backup_deleted`,
`backup_settings_updated`, `backup_auto_failed` (автоматический запуск с
`actor: "scheduler"` пишет `backup_created` при успехе и `backup_auto_failed`
при ошибке).

Каждая запись журнала также публикуется событием `audit` в SSE/WebSocket.

### API-ключи (только `admin`)

| Метод и путь | Описание |
| --- | --- |
| `GET /api/platform/api-keys` | список ключей без хеша: `{apiKeys:[{id,name,prefix,role,createdAt,expiresAt,lastUsedAt,revoked}], roles:["viewer","operator","admin"]}` |
| `POST /api/platform/api-keys` | создать ключ |
| `DELETE /api/platform/api-keys/{id}` | отозвать ключ (помечает `revoked=true`, не удаляет запись) |

Тело создания:

```json
{ "name": "Home Assistant", "role": "operator", "expiresAt": 0 }
```

- `name` — строка 1..64 символа;
- `role` — `viewer`, `operator` или `admin` (по умолчанию `viewer`);
- `expiresAt` — необязательное время истечения в мс; если задано, должно быть
  в будущем.

Ответ `201`: `{"ok":true,"key":"rmk_...","apiKey":{...}}`. Открытый `key`
показывается только здесь. Отзыв: `200 {"ok":true,"id":"...","revoked":true}`;
неизвестный ключ — `404`. Создание и отзыв пишутся в журнал безопасности и
публикуют событие `platform`.

## HTTP Engine

Движок выполняет HTTP-запросы с ретраями, таймаутами, ограничением размера
ответа, разбором JSON, статистикой по хостам и именованными очередями.

### `POST /api/platform/http/request` — operator

Синхронно выполняет запрос. Тело — объект `Request`:

```json
{
  "method": "GET",
  "url": "http://127.0.0.1:18999/status",
  "headers": {"X-Test": "1"},
  "body": null,
  "contentType": "application/json",
  "auth": {"type": "bearer", "token": "..."},
  "timeoutMs": 5000,
  "retries": 1,
  "retryDelayMs": 200,
  "maxBodyBytes": 1048576,
  "insecureSkipVerify": false,
  "followRedirects": true
}
```

- `url` обязателен, абсолютный `http://` или `https://`.
- `method`: `GET` (по умолчанию), `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`,
  `OPTIONS`.
- `auth.type`: `""`/`none`, `basic` (`username`,`password`), `bearer` (`token`),
  `header` (`header`,`value`).
- `timeoutMs`: 0..300000; `retries`: 0..10; `retryDelayMs`: 0..60000;
  `maxBodyBytes`: 0..67108864 (по умолчанию 4 МиБ для движка и 1 МиБ для
  опроса внешних устройств).
- `body` может быть JSON-значением или строкой; `contentType` задаёт
  Content-Type.

Ответ — `Response` (HTTP-статус самого platform-эндпоинта всегда `200`, если
запрос дошёл до движка; ошибка транспорта/валидации отражается в полях):

```json
{
  "status": 200, "ok": true,
  "headers": {"Content-Type": "application/json"},
  "body": "{\"power\":12.5}",
  "json": {"power": 12.5},
  "durationMs": 12, "attempts": 1
}
```

При ошибке: `ok=false`, `error="..."`; для не-2xx ответа `status` содержит
код, `body` — тело, `error` — описание.

### `GET /api/platform/http/stats` — viewer

Возвращает `Stats`: общие счётчики `requests`, `failures`, `retries`,
`inFlight`, `totalMs`, разбивку `byHost`, список `queues`, `jobCount`,
`startedAt`.

### `GET /api/platform/http/jobs` — viewer

Параметр `limit` (по умолчанию 50, максимум 200). Ответ:
`{"jobs":[...],"queues":[{name,depth,active,workers,completed,failed}]}`.

### `POST /api/platform/http/jobs` — operator

Ставит запрос в именованную очередь и сразу возвращает `202` с заданием.

```json
{
  "queue": "default",
  "workers": 2,
  "request": {"method": "POST", "url": "http://127.0.0.1:18999/hook", "body": {"x": 1}}
}
```

`queue` соответствует `^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$` (по умолчанию
`default`); `workers` > 0 при необходимости создаёт/настраивает очередь.
Задание `Job`: `{id, queue, status, createdAt, startedAt?, finishedAt?,
request, response?, error?}`, статусы `queued|running|done|failed`. История
заданий ограничена 200 записями.

### `GET /api/platform/http/jobs/{id}` — viewer

Возвращает задание или `404 unknown job`.

## Устройства, комнаты и шаблоны

Устройства хранятся в `config/config.json` (`devices[]`) и меняются через
атомарную валидацию/сохранение/перезагрузку конфигурации. Комнаты и
метаданные устройств — в `data/platform.json`.

### Устройства

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/devices` | viewer | `{devices:[{device,meta,status}], rooms, templates:[builtin...], userTemplates:[...]}` |
| `GET /api/platform/devices/{id}` | viewer | `{device,meta,status}` или `404 unknown device` |
| `POST /api/platform/devices` | operator | создать устройство (тело — `config.Device`), `201 {ok,device}` |
| `PUT /api/platform/devices/{id}` | operator | заменить устройство; `id` менять нельзя (`400`) |
| `DELETE /api/platform/devices/{id}` | operator | удалить устройство и его `deviceMeta`; `409`, если на устройство ссылаются Matter-endpoint-ы (`endpoints` в ответе) |
| `PATCH /api/platform/devices/{id}/meta` | operator | обновить метаданные |

`POST` присваивает `id` вида `dev_...`, если он пуст; `id` должен
соответствовать `[a-zA-Z0-9._-]`. Конфликт `id` — `409`. Ошибки валидации
конфигурации — `400 {"error":"validation failed","details":[...],"warnings":[...]}`.
Поля `intervalSec` датчиков/устройств должны быть не меньше 5 (см. валидацию
конфигурации).

`PATCH .../meta` принимает любые из полей: `roomId`, `driver`, `template`,
`notes`, `tags` (массив строк), `favorite` (bool). `roomId` должен ссылаться
на существующую комнату (`400 unknown room`). Ответ: `{ok:true, meta}`.

### Комнаты

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/rooms` | viewer | `{rooms:[{room, devices:<количество>}]}` |
| `POST /api/platform/rooms` | operator | создать комнату (`{id?,name,icon?,notes?}`), `201 {ok,room}` |
| `PUT /api/platform/rooms/{id}` | operator | изменить `name`, `icon`, `notes` (частичное тело) |
| `DELETE /api/platform/rooms/{id}` | operator | удалить комнату и очистить `roomId` у устройств (`404 unknown room`) |

`name` обязателен и не может быть пустым; `id` (если задан) — `[a-zA-Z0-9._-]`,
дубликат — `409`.

### Шаблоны устройств

Встроенные шаблоны (`builtin-*`) доступны только для чтения: их изменение
или удаление возвращает `409`, а создание устройства из них разрешено.
Пользовательские шаблоны хранятся в `platform.json`.

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/templates` | viewer | `{templates:[{template,builtin}]}` |
| `POST /api/platform/templates` | operator | создать шаблон (`201`), `id` пустой → `tpl_...` |
| `PUT /api/platform/templates/{id}` | operator | изменить пользовательский шаблон |
| `DELETE /api/platform/templates/{id}` | operator | удалить пользовательский шаблон |
| `POST /api/platform/templates/{id}/devices` | operator | создать устройство из шаблона |

`DeviceTemplate`: `{id?,name,description?,vendor?,model?,definition}`.
`definition` — `config.Device`, проверяется валидатором конфигурации.
`POST .../devices` принимает переопределения `{id?,name,url?,method?,
intervalSec?,timeoutSec?,enabled?}`; если у шаблона нет URL и он не передан —
`400`. Ответ `201`: `{ok:true, device, template:"<id>"}`; в `deviceMeta`
созданного устройства записывается `template`.

## Sensor Engine

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/sensors` | viewer | `{sensors:[{sensor,meta?,room?}], rooms}` |
| `GET /api/platform/sensors/history` | viewer | история и агрегаты |
| `PATCH /api/platform/sensors/{device}/{sensor}` | operator | изменить калибровку |

`SensorInfo` (`sensor`): `{device, deviceName?, sensor, name?, type, topic,
value?, known, ts?, scale, offset, min?, max?, fractionDigits?, unit?}`.

`PATCH` принимает любые поля `Patch`: `scale` (число), `offset` (число),
`min` (число), `max` (число), `fractionDigits` (целое), `unit` (строка),
`name` (строка). `null`/отсутствующее поле не меняется. Устройство
перезагружается после сохранения; ответ `200 {ok:true, sensor}`. Ошибки
валидации — `400`.

`GET /api/platform/sensors/history`:

- `topic=<тема>` — напрямую; либо `device=<id>&sensor=<id>` (неизвестный
  сенсор — `404 unknown sensor`, отсутствие параметров — `400`);
- `since`, `until` — границы в мс (0 = без границы);
- `maxPoints` — 1..5000 (по умолчанию 500; иное значение — `400`).

Ответ `SeriesResult`:

```json
{
  "topic": "router.ext.shelly.temp",
  "total": 120, "returned": 50, "downsampled": true,
  "from": 0, "to": 0,
  "stats": {"count": 120, "min": 18.1, "max": 24.7, "avg": 21.3, "first": 19.2, "last": 22.0},
  "samples": [{"ts": 1797856725854, "value": 21.5}]
}
```

Если история пуста, `samples` — пустой массив, `stats` отсутствует.
Прореживание усредняет последовательные выборки в не более чем `maxPoints`
корзин; `stats` считается по полному отфильтрованному диапазону.

## Relay Engine

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/relays` | viewer | `{relays:[...], groups:[...]}` |
| `POST /api/platform/relays/{device}/{control}/set` | operator | установить состояние |
| `POST /api/platform/relays/{device}/{control}/toggle` | operator | переключить состояние |
| `GET /api/platform/relay-groups` | viewer | `{groups:[...]}` |
| `POST /api/platform/relay-groups` | operator | создать группу, `201 {ok,group}` |
| `PUT /api/platform/relay-groups/{id}` | operator | изменить группу |
| `DELETE /api/platform/relay-groups/{id}` | operator | удалить группу |
| `POST /api/platform/relay-groups/{id}/switch` | operator | переключить группу |

Тело `set`: `{"on": true}` **или** `{"value": "on"|"off"|"true"|"false"}`
(также принимаются `1/0`, `вкл/выкл`; иное — `400 value must be
on/off/true/false`). Ответ `set`/`toggle`: `{ok:true, device, control, value}`.
Неизвестное реле — `404`, ошибка устройства — `502`, сбой движка — `503`.

Группа: `{id?, name, members:[{device, control}, ...]}`. При создании без `id`
присваивается `rgrp_...`; дубликат — `409`, ошибка валидации — `400`.
`switch` принимает `{"on":true}` или `{"value":"on"}`; без тела/полей —
переключает текущее состояние группы. Возвращает `GroupResult`:
`{groupId, value, ok, results:[{device, control, ok, value, error?}]}`.
HTTP-статус `200`, если все участники успешны, иначе `502` (с полным отчётом
по каждому участнику).

## Automation Engine

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/automations` | viewer | `{automations:[...]}` |
| `GET /api/platform/automations/runs` | viewer | `{runs:[...]}` (параметр `limit`, 1..200, по умолчанию 50) |
| `POST /api/platform/automations` | operator | создать, `201 {ok,automation}` |
| `PUT /api/platform/automations/{id}` | operator | заменить (метаданные запусков сохраняются) |
| `DELETE /api/platform/automations/{id}` | operator | удалить |
| `POST /api/platform/automations/{id}/run` | operator | выполнить вручную |

Автоматизация:

```json
{
  "id": "auto_...",
  "name": "Ночью выключить свет",
  "description": "",
  "enabled": true,
  "triggers": [
    {"type": "state", "condition": {"topic": "router.ext.sensor.temp", "op": "gt", "value": 28}},
    {"type": "schedule", "at": "23:30", "days": [1,2,3,4,5]},
    {"type": "schedule", "everySec": 300}
  ],
  "do": [{"action": "light_off"}],
  "forMs": 5000,
  "cooldownMs": 60000
}
```

Правила валидации (`automation.Validate`):

- `id` (если задан) — `[a-zA-Z0-9._-]`, иначе `auto_...`;
- `triggers` — минимум один триггер типа `state` или `schedule`;
- `state` требует `condition` в формате `config.Condition` (те же операторы,
  что у фильтров: `eq`, `ne`, `gt`, `gte`, `lt`, `lte`, `contains`, `regex`,
  `exists`, `changed`, а также `all`/`any`);
- `schedule`: либо `everySec` (1..604800, не более 7 суток), либо `at` в
  формате `HH:MM` (локальное время); одновременно задавать нельзя; `days` —
  необязательный список дней недели `0..6` (0 = воскресенье);
- `do` — минимум один шаг (`action`, `http` или `set` — формат `config.Step`);
- `forMs` и `cooldownMs` — 0..86400000.

`POST .../{id}/run` возвращает `RunRecord`; если выполнение не удалось —
HTTP `502` (сам `RunRecord` при этом содержит `ok:false`, `error`, `steps`).
Неизвестная автоматизация — `404`. `RunRecord`: `{id, automationId, name?,
trigger:"state"|"schedule"|"manual", ok, ts, ms, topic?, value?, error?,
steps:[{kind:"set"|"http"|"action", action?, topic?, ok, code?, error?, ms?}]}`.
История запусков ограничена движком; каждый запуск публикуется событием
`automation`.

## Network Manager

Все маршруты требуют роль `viewer`.

| Метод и путь | Описание |
| --- | --- |
| `GET /api/platform/network/interfaces` | `{interfaces:[{name,index,mtu,hardwareAddr?,flags,up,loopback,addrs}]}` (stdlib, ошибка — `502`) |
| `GET /api/platform/network/routes` | результат системной таблицы маршрутов (`ip route` / аналог) |
| `GET /api/platform/network/neighbors` | таблица соседей (`ip neigh` / `arp`) |
| `GET /api/platform/network/dns` | `DNSInfo` (`/etc/resolv.conf`: `source`, `servers`, `search?`, `raw?`, `error?`) |
| `GET /api/platform/network/ping?host=...&count=...&timeoutSec=...` | `PingResult` |

Для таблиц маршрутов/соседей используется честный формат `CommandOutput`:
`{available, command?, raw?, error?}` — если утилита недоступна, это
отражается в `available:false`/`error`, а не имитируется. `limit` не
предусмотрен.

`ping`: `host` обязателен (`400 host is required`), `count` — 1..10 (по
умолчанию 4), `timeoutSec` — 1..30 (по умолчанию 2); выход за диапазон —
`400`. Ответ `PingResult`: `{host, ok, command, raw?, error?, durationMs}`.
Таймаут контекста — `count*timeoutSec+5` секунд.

## Diagnostics

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/diagnostics/health` | viewer | health-проверки и общий `status` |
| `GET /api/platform/diagnostics/system` | viewer | системные сведения (версии, ОС, память и т.п.) |
| `GET /api/platform/diagnostics/logs?limit=200&source=all` | viewer | журналы |
| `GET /api/platform/diagnostics/report` | viewer | скачать JSON-отчёт |
| `GET /api/platform/diagnostics/selftest` | operator | самотест |

`logs`: `limit` — 1..1000 (по умолчанию 200); `source`:
- `matter` → `{matter:[...]}`;
- `all` → `{logs:[...], matter:[...]}`;
- пусто или иное значение → `{logs:[...]}`.

`GET .../report` возвращает вложение
`application/json; charset=utf-8` с
`Content-Disposition: attachment; filename="router-matter-diagnostics-<UTC YYYYMMDD-HHMMSS>.json"`
и `Cache-Control: no-store`. Содержимое: `generatedAt`, `version`, `health`,
`system`, `logs` (200), `matterLogs`.

`GET .../selftest` возвращает отчёт самотеста; HTTP `200` при `ok:true`,
иначе `500` (с тем же JSON-отчётом).

## Backup Manager

Каталог хранения — `<каталог platform.json>/backups` (по умолчанию
`data/backups`). Архив — `tar.gz` с `manifest.json` и файлами. Текущая
версия манифеста — `2`:

- `config/config.json` (обязательно);
- `platform/platform.json` (если существует);
- `data/history.jsonl`, `data/automation-runs.jsonl`,
  `data/automation-state.json` (если существуют в каталоге данных рядом с
  `platform.json`);
- `matter/...` — файлы Matter storage (`matter.storagePath`), кроме
  временных `matter.lock` и `matter.pid`; символьные ссылки и специальные
  файлы пропускаются.

Архивы манифеста версии 1 (`config` + `platform`) по-прежнему читаются,
импортируются и восстанавливаются; записи `data/*` и `matter/*` в манифесте
v1 запрещены. Манифест:

```json
{
  "format": "router-matter-backup",
  "version": 2,
  "createdAt": 1797856725854,
  "appVersion": "0.1.0",
  "files": [
    {"name": "config/config.json", "size": 1234, "sha256": "<hex>"},
    {"name": "platform/platform.json", "size": 567, "sha256": "<hex>"},
    {"name": "data/history.jsonl", "size": 891, "sha256": "<hex>"},
    {"name": "data/automation-runs.jsonl", "size": 120, "sha256": "<hex>"},
    {"name": "data/automation-state.json", "size": 64, "sha256": "<hex>"},
    {"name": "matter/router-matter/chip.json", "size": 2048, "sha256": "<hex>"}
  ]
}
```

Ограничения: размер архива ≤ 16 МиБ (`maxArchiveBytes`), каждого файла ≤
4 МиБ, суммарный распакованный объём ≤ 16 МиБ; имена записей только из
белого списка; имя бэкапа должно соответствовать
`^[A-Za-z0-9][A-Za-z0-9._-]*\.tar\.gz$` и не содержать `..`. Пути под
`matter/` проверяются покомпонентно: запрещены `..`, `.`, пустые компоненты,
абсолютные пути, обратные слэши, `:`, NUL и зарезервированные имена Windows
(`CON`, `NUL`, `COM1`…); лишние записи и дубликаты отклоняются.

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/backups` | viewer | `{backups:[Meta], dir, settings:SettingsView}` (новые первыми; повреждённые — с `valid:false,error`) |
| `PUT /api/platform/backups/settings` | admin | сохранить расписание/ротацию, `{ok,settings}` |
| `POST /api/platform/backups` | admin | создать архив из текущих файлов, `201 {ok,backup}` |
| `POST /api/platform/backups/import` | admin | импортировать архив из тела запроса |
| `GET /api/platform/backups/{name}/download` | admin | скачать архив (`application/gzip`, attachment) |
| `POST /api/platform/backups/{name}/restore` | admin | восстановить архив |
| `DELETE /api/platform/backups/{name}` | admin | удалить архив |

`SettingsView`: `{auto, intervalHours, keep, lastAutoAt?, lastOk, lastError?,
nextAutoAt?}`. По умолчанию `auto:false`, `intervalHours:24` (допустимо
1…720), `keep:10` (допустимо 1…100); настройки хранятся в
`data/platform.json` в поле `backup`. `PUT` принимает
`{auto?, intervalHours?, keep?}` (опущенные поля не меняются); выход за
диапазон или некорректный JSON → `400`. Изменение пишет событие
`backup_settings_updated`.

Планировщик работает в фоне: при `auto:true` очередной автобэкап запускается
через `intervalHours` после последней попытки (`lastAutoAt`) или сразу, если
попыток ещё не было. Результат сохраняется в `lastOk`/`lastError`, в журнал
безопасности пишется `backup_created` (успех) или `backup_auto_failed`
(ошибка) с `actor:"scheduler"`; при ошибке следующая попытка — через полный
интервал. `nextAutoAt` = `lastAutoAt + intervalHours` (если `auto:true`).

Имя при создании: `backup-<UTC YYYYMMDD-HHMMSS>.tar.gz` (при совпадении —
`-1`, `-2`, ...). Ротация хранит последние `keep` **автоматических** бэкапов
(`backup-*.tar.gz`, по умолчанию 10); импортированные (`imported-*`) и
вручную названные архивы не удаляются автоматически.

Импорт: тело — сырой gzip/tar архив (`Content-Type: application/gzip` или
любой); имя берётся из query `name`, иначе из заголовка `X-Backup-Name`,
иначе `imported-<UTC YYYYMMDD-HHMMSS>.tar.gz`. Некорректное/занятое имя
заменяется на `imported-...` с уникальным суффиксом. Тело > 16 МиБ → `413
archive is larger than 16 MiB`. Архив проверяется полностью: gzip, tar, белый
список записей, манифест, размеры и SHA-256 каждого файла, валидность
конфигурации, JSON платформы, построчный JSON в `data/*.jsonl` и JSON-объект
в `data/automation-state.json`; ошибки → `400`.

`Restore`: проверяет архив, сохраняет текущие `config.json`,
`platform.json`, файлы `data/*` как `<path>.pre-restore-<unixSec>` (при
совпадении с уже существующим — с суффиксом `-<nano>`), а текущий каталог
Matter storage переименовывает в `<storage>.pre-restore-<unixSec>`. Новые
файлы пишутся атомарно; Matter storage сначала собирается во временном
каталоге рядом и подменяется rename. Если в архиве есть Matter-файлы,
требуется совпадение `matter.storagePath` из архивного `config.json` с
текущим каталогом storage; замена корня ФС или каталога, содержащего
`config.json`, `platform.json` или каталог данных, запрещена (`400`).

В демоне восстановление останавливает sidecar и движок автоматизаций, затем
перезагружает конфигурацию, платформенное хранилище (in-place
`Store.Reload`), историю (`ReloadHistory`), `automation-runs.jsonl` /
`automation-state.json` (`ReloadPersistence`), настройки бэкапов и
перезапускает sidecar и автоматизации. `data/*` и `matter/*`,
отсутствующие в архиве, не затрагиваются. Ответ `200`:
`{ok:true,result:{name,restoredAt,files,configPath,platformPath?,
platformRestored,historyRestored?,automationRestored?,matterRestored?,
matterStoragePath?,matterFiles?,appVersion?}}`. Ошибка на этапе
записи/перезагрузки — `500` (с `result`, если файлы уже частично записаны);
ошибка валидации архива/несовпадение storage — `400`. Неизвестный файл —
`404`, некорректное имя — `400`/`404` по правилам `safeName`/`Path`.
`Meta`: `{name,size,createdAt?,appVersion?,files?,valid,imported?,error?}`.

## Plugin System

Плагин — внешний процесс. Он получает JSON-payload в stdin (с завершающим
`\n`; `nil` превращается в `{}`), печатает произвольный вывод в stdout,
который, если является корректным JSON, попадает в `output`. Окружение —
`os.Environ()` плюс переменные плагина (ключи сортируются по алфавиту перед
добавлением). `command` — строка (запуск через shell) либо массив строк
(argv, без shell). `timeoutMs` — 100..120000 (0 → 10000). Вывод (stdout и
stderr) ограничен 64 КиБ; при превышении stdout дополняется
`\n… (truncated)`.

| Метод и путь | Роль | Описание |
| --- | --- | --- |
| `GET /api/platform/plugins` | viewer+ | `{plugins:[{plugin,stats}]}`; для не-`admin` значения `env` маскируются `"***"` |
| `GET /api/platform/plugins/{id}` | admin | `{plugin,stats}` (env открыт) |
| `POST /api/platform/plugins` | admin | создать, `201 {ok,plugin}` |
| `PUT /api/platform/plugins/{id}` | admin | изменить |
| `DELETE /api/platform/plugins/{id}` | admin | удалить |
| `POST /api/platform/plugins/{id}/invoke` | admin | выполнить |
| `GET /api/platform/plugins/history` | admin | `{history:[Invocation], stats}` (limit 1..100, по умолчанию 50) |

`Platform.Plugin`:

```json
{
  "id": "env_plugin",
  "name": "Env Plugin",
  "description": "demo",
  "command": ["sh", "-c", "cat; echo '{}'"],
  "env": {"TOKEN": "secret"},
  "timeoutMs": 10000,
  "workDir": "",
  "enabled": true
}
```

Правила: `id` — `[a-zA-Z0-9._-]` (пустой → `plg_...`), `command`
необязательно массив/строка (пустой запрещён), имена `env` —
`[A-Za-z_][A-Za-z0-9_]*`, значения без NUL, `workDir` (если задан) должен
быть существующим каталогом на момент вызова. `enabled:false` запрещает
вызов (`409`).

Вызов: тело `{"payload": <любое JSON>, "timeoutMs": 5000}`. `timeoutMs`
необязателен; если задан — 100..120000 (`400` иначе). Таймаут процесса —
`timeoutMs` плагина (по умолчанию 10000) или переопределение из тела;
контекст HTTP-запроса — 30+5 секунд по умолчанию, либо
`timeoutMs+5s` при переопределении. Ответ `200` при успехе или `502` при
`ok:false` — объект `Invocation`:

```json
{
  "id": "inv-2", "pluginId": "env_plugin", "ok": true, "exitCode": 0,
  "stdout": "{}", "output": {}, "ms": 12, "ts": 1797856793311
}
```

Поля `stdout`/`stderr` опускаются, если пусты, `output` — только если stdout
разобран как JSON. При ошибке `error` содержит причину (при ненулевом коде
и непустом stderr — первую строку stderr). Коды ошибок до запуска: `404`
неизвестный плагин, `409` выключен, `400` неверный `timeoutMs`/JSON, `502`
ошибка выполнения. История вызовов — до 100 последних, статистика по каждому
плагину: `{invocations, failures, lastRun?, lastOk?, lastError?, lastMs?}`.
Каждый вызов публикует событие `plugin`.

## Matter Core, Bridge и Controller

### `GET /api/platform/matter/status` — viewer

```json
{
  "enabled": true,
  "mode": "sidecar",
  "config": {
    "deviceName": "Router", "vendorId": 65521, "productId": 32768,
    "passcode": 20202021, "discriminator": 3840, "port": 5540,
    "controlPort": 8790, "storagePath": "./data/matter",
    "sidecarDir": "../matter-sidecar", "endpoints": 2, "buttons": 1
  },
  "status": { "running": true, "state": "running", "pid": 1234, "sidecar": {...}, "error": "" }
}
```

`status` — состояние супервизора sidecar (`matter.Manager`): `running`, `pid`,
`restarts`, `state`, `error`, а также `sidecar` — последний снимок
`GET /status` локального control API sidecar (если sidecar запущен).

### Прокси Matter Controller

Go-прокси обращается к control API sidecar на
`http://127.0.0.1:<matter.controlPort>` (по умолчанию `8790`).

| Метод и путь | Роль | Тело / параметры |
| --- | --- | --- |
| `GET /api/platform/matter/controller/nodes` | viewer | без тела; таймаут прокси 10 с |
| `POST /api/platform/matter/controller/discover` | operator | `{timeoutMs?, vendorId?, productId?, discriminator?}` |
| `POST /api/platform/matter/controller/commission` | operator | `{pairingCode?}` или `{passcode, discriminator?, vendorId?, productId?}`, `timeoutMs?` |
| `POST /api/platform/matter/controller/decommission` | operator | `{id?|nodeId?, force?, timeoutMs?}` |

Таймауты Go-прокси: `discover` — по умолчанию 15000 мс, clamp
1000..300000; `commission` — по умолчанию 90000 мс, clamp 5000..300000;
`decommission` — по умолчанию 45000 мс, clamp 5000..300000 (контекст прокси
`timeoutMs + 5 с`). В самом sidecar `timeoutMs` также ограничивается
1000..300000. `vendorId`/`productId` — целые 1..65535,
`discriminator` — 0..4095. Для `commission` нужен `pairingCode` (непустая
строка) либо `passcode` 1..99999998; для `decommission` — `id` или `nodeId`.
`force:true` удаляет узел локально, даже если удалённое
decommission завершилось ошибкой (в ответе будет `forced:true` и `warning`).

Успешный ответ — JSON sidecar:
- nodes: `{ok:true, count, nodes:[{id, peerAddress?, online?, commissioned?, name?, vendorId?, productId?}]}`;
- discover: `{ok:true, timeoutMs, count, nodes:[...]}`;
- commission: `{ok:true, timeoutMs, node:{...}}`;
- decommission: `{ok:true, node, decommissioned, forced, removed, warning?}`.

Коды ошибок: `503`, если sidecar не запущен (`ErrNotRunning` или
`matter manager is not available`), либо sidecar вернул 503; `502` при
транспортной ошибке/ошибке sidecar (включая неуспешный decommission без
`force`); `400` при неверном JSON/валидации; `409`, если уже выполняется
другая операция контроллера (single-flight в sidecar). Тело запроса в
sidecar ограничено 64 КиБ.

### Локальный control API sidecar

Sidecar (`matter-sidecar/index.js`) слушает только `127.0.0.1:<RM_CONTROL_PORT>`
(по умолчанию 8790):

- `GET /status` — состояние моста: `state`, `commissioned`, `pairingCodes?
  {manualPairingCode, qrPairingCode}`, `endpoints`, `buttons`, `endpointDetails`,
  `buttonDetails`, `skipped`, `controller:{nodes,commissioned}`, `matterVersion`,
  `updatedAt`, а также поля ошибки опроса при `degraded`.
- `GET /controller/nodes` — список узлов контроллера `ServerNode.peers`.
- `POST /controller/discover|commission|decommission` — операции контроллера
  (см. тела выше).
- `POST /commission` — перевести мост в commissionable mode
  (`enterCommissionableMode`); ошибка → `409`.
- Неизвестный маршрут → `404 {"error":"not found"}`.

### Ограничения Matter-стека

- **Мост**: поддерживаются типы `temperature`, `humidity`, `pressure`,
  `illuminance`, `contact`, `switch`, `outlet`, `number`. Для `number`
  кластер выбирается по `unit`: температура (`°C`/`c`/`celsius`/`degC`,
  `°F`/`f`/`fahrenheit`/`degF`, `K`/`kelvin`), влажность
  (`%`, `%rh`, `rh`, `percent`, `pct`), давление (`hPa`/`mbar`, `kPa`, `Pa`,
  `bar`, `psi`, `mmHg`, `inHg`, `atm`, `torr`), освещённость (`lux`/`lx`),
  мощность (`W`/`kW`/`mW`/`MW`), напряжение (`V`/`mV`/`kV`), ток
  (`A`/`mA`/`kA`), частота (`Hz`/`kHz`/`MHz`), энергия
  (`Wh`/`kWh`/`mWh`/`MWh`), поток (`m3/h`, `m³/h`, `l/h`, `l/min`, `lpm`,
  `l/s`, `m3/s`, `m3/min`, `gpm`, `gph`). Регистр `mW`/`MW` и `mWh`/`MWh`
  различается: `m` — милли-, `M` — мега-, нижний регистр `mw`/`mwh`
  трактуется как милли-. Значения пересчитываются в единицы Matter
  (`°C×100`, `%×100`, `hPa`, лог-шкала lux, `mW`/`mV`/`mA`/`mHz`/`mWh`,
  `10×m3/h`). Для сенсорных кластеров значения и `min`/`max` (для `number` —
  в его `unit`) ограничиваются допустимыми диапазонами кластера; частота
  ограничена `0..1000000 mHz` (до 1000 Гц), энергия — неотрицательная.
  Электрические измерения публикуются через `ElectricalSensor` (device type
  1296), поток — через `FlowSensor`; один endpoint содержит одно измерение.
  Без `unit` или с неподдерживаемой единицей сенсор попадает в `skipped` с
  причиной и списком поддерживаемых единиц. Запись доступна для
  `switch`/`outlet` (через `write.action` или `write.device`/`write.control`)
  и кнопок.
- **Контроллер**: используется `ServerNode.peers` (`discover`, `commission`,
  `ClientNode`, `decommission`) с IP/mDNS и PASE/CASE. BLE/Thread-транспорты
  недоступны на роутере без адаптеров и не имитируются.
- Хранилище Matter (ключи, fabrics) — в `matter.storagePath`; удаление
  каталога равнозначно factory reset. После смены passcode/discriminator
  устройство нужно сопрягать заново.
- Для работы sidecar нужен Node.js 20+ и установленные зависимости
  `matter-sidecar/node_modules` (`npm install --omit=dev`).

## WebSocket `/api/ws`

Эндпоинт реализован по RFC 6455 средствами стандартной библиотеки Go.
Аутентификация — как у platform API (мастер-токен, API-ключ с любой ролью,
cookie сессии в режиме `password`, `none`).

### Рукопожатие

Требования к запросу:

- `Connection` содержит `upgrade` и `Upgrade: websocket` (иначе `400
  websocket upgrade required`);
- `Sec-WebSocket-Version: 13` (иначе `426` с заголовком
  `Sec-WebSocket-Version: 13`);
- непустой `Sec-WebSocket-Key` (иначе `400`);
- если присутствует `Origin` — он должен проходить `sameOrigin` (иначе `403
  cross-origin websocket rejected`).

Для браузерного `WebSocket` нельзя задать произвольные заголовки, поэтому
используйте `?token=<мастер-токен>` или `?token=rmk_...` (либо `api_key=`,
`?token=` через `extractAPIKey`), для SSE `/api/events` — `?token=...`.

Сразу после переключения протокола сервер отправляет:

```json
{
  "type": "hello",
  "ts": 1797856725854,
  "version": "0.1.0",
  "actor": {"name": "token", "role": "admin", "via": "token"},
  "commands": ["ping", "state", "topics"]
}
```

Для API-ключа `actor` имеет `name:"key:<id>"`, `role` из ключа,
`via:"api-key"`.

### События сервера

Каждое событие хаба приходит в виде
`{"type":"<event>","data":<payload>,"ts":<ms>}`. Типы событий: `state`,
`log`, `audit`, `trigger`, `matter`, `automation`, `plugin`, `platform`.
`platform` публикуется при изменениях платформы:
`{kind, detail, ts}`. Поток SSE `/api/events` получает те же события с
именами `event: <type>` и `data: <payload>`, начиная с `event: hello`.

### Команды клиента

Клиент отправляет текстовые фреймы JSON. Имя команды берётся из `type`,
если пусто — из `command`, затем из `cmd` (регистр не важен, пробелы
обрезаются). Если в команде есть `id`, он возвращается в ответе как есть
(эхо). Примеры:

```json
{"type":"ping","id":1}
{"type":"state","topic":"router.wan.up","id":"s1"}
{"type":"state","limit":50,"id":"s2"}
{"type":"topics","pattern":"router.ext.*","id":"t1"}
```

Ответы:

| Команда | Ответ |
| --- | --- |
| `ping` | `{"type":"pong","ts":<ms>,"id"?:...}` |
| `state` с `topic` | `{"type":"state","topic":...,"exists":true|false,"entry"?:{"value":...,"ts":...,"source"?},"id"?}` |
| `state` без `topic` | `{"type":"state","entries":{...},"total":N,"truncated":bool,"id"?}`; `limit` по умолчанию 200, максимум 1000; темы сортируются |
| `topics` | `{"type":"topics","pattern":...,"topics":[...],"id"?}`; список отсортирован |
| неизвестная команда | `{"type":"error","error":"unknown command: <name>"}` |
| невалидный JSON | `{"type":"error","error":"invalid JSON: ..."}` |

Шаблоны тем (`state.Match`): `*` соответствует ровно одному сегменту между
точками, `**` — остатку темы (в том числе нескольким сегментам), `*` или
`**` целиком соответствуют любой теме; без `*` требуется точное совпадение.
Например, `router.*` совпадает с `router.wan`, но не с `router.ext.temp`;
для вложенных тем используйте `router.ext.smoke_plug.*` или `router.**`.

### Ограничения и закрытия

- Размер одного сообщения (включая склеенные фрагменты) — не более 1 МиБ;
  превышение → close `1009 message too big`.
- Бинарные фреймы → close `1003 binary frames are not supported`.
- Нарушение протокола (неожиданное продолжение, неизвестный opcode и т.п.)
  → close `1002`.
- Сервер шлёт ping-фреймы каждые 30 секунд; ожидание pong — 90 секунд.
- Медленные клиенты не блокируют демон: события из хаба доставляются через
  буферизованные каналы с отбрасыванием при переполнении (актуально и для
  SSE).

## Хранилище `data/platform.json`

Путь по умолчанию: `<каталог config.json>/../data/platform.json`. Если задан
`RM_DATA_DIR`, используется `<RM_DATA_DIR>/platform.json` (каталог
приводится к абсолютному). Файл создаётся при первом запуске; запись
атомарная (временный файл + rename), рядом поддерживается резервная копия
`platform.json.bak`.

Схема (`version: 1`):

```json
{
  "version": 1,
  "rooms": [
    {"id": "room_...", "name": "Гостиная", "icon": "sofa", "notes": "", "createdAt": 0, "updatedAt": 0}
  ],
  "deviceMeta": {
    "shelly": {
      "roomId": "room_...", "driver": "http", "template": "tpl_...",
      "notes": "", "tags": ["light"], "favorite": true, "updatedAt": 0
    }
  },
  "templates": [
    {"id": "tpl_...", "name": "Мой шаблон", "description": "", "vendor": "", "model": "",
     "definition": { "...": "config.Device" }, "createdAt": 0, "updatedAt": 0}
  ],
  "automations": [
    {"id": "auto_...", "name": "", "description": "", "enabled": true,
     "triggers": [], "do": [], "forMs": 0, "cooldownMs": 0,
     "createdAt": 0, "updatedAt": 0, "lastRun": 0, "lastOk": false,
     "lastError": "", "runCount": 0}
  ],
  "relayGroups": [
    {"id": "rgrp_...", "name": "Свет", "members": [{"device": "shelly", "control": "relay0"}],
     "createdAt": 0, "updatedAt": 0}
  ],
  "plugins": [
    {"id": "env_plugin", "name": "Env Plugin", "description": "", "command": ["echo", "{}"],
     "env": {"KEY": "VALUE"}, "timeoutMs": 10000, "workDir": "", "enabled": true,
     "createdAt": 0, "updatedAt": 0}
  ],
  "apiKeys": [
    {"id": "key_...", "name": "Viewer Key", "prefix": "rmk_xxxxxxxx", "hash": "<sha256 hex>",
     "role": "viewer", "createdAt": 0, "expiresAt": 0, "lastUsedAt": 0, "revoked": false}
  ],
  "securityLog": [
    {"ts": 0, "kind": "api_key_created", "actor": "token", "remote": "127.0.0.1",
     "detail": "key key_... role viewer", "ok": true}
  ],
  "controller": {"<nodeId>": "Метка"},
  "backup": {
    "auto": true, "intervalHours": 24, "keep": 10,
    "lastAutoAt": 0, "lastOk": false, "lastError": ""
  },
  "lastModified": 0
}
```

Поля с пустыми значениями сериализуются с `omitempty` и могут отсутствовать.
Для `backup` опущенные или нулевые `intervalHours`/`keep` означают значения
по умолчанию 24 и 10; `auto` по умолчанию выключен. `lastAutoAt` — время
последней попытки автобэкапа (успешной или нет) в миллисекундах Unix.

Восстановление при открытии (`platform.Open`) и перезагрузке (`Store.Reload`):

- Если основной файл отсутствует, но есть валидный `platform.json.bak`,
  данные восстанавливаются из `.bak`.
- Если основной файл повреждён (не Read или не JSON), он переименовывается в
  `platform.json.corrupt-<unixNano>`, после чего выполняется попытка
  восстановления из `.bak`; при успехе `.bak` копируется в основной файл,
  иначе создаётся чистое хранилище. Причина попадает в `Warnings()` и
  отображается в `overview.warnings` и статусе подсистемы `platform`.
- `Reload` (используется после восстановления бэкапа) читает файл заново;
  если основной файл повреждён, он также пробует `.bak`.

При изменении данных `Store.Update` сохраняет файл и уведомляет подписчиков
событием `platform`. Существующий `config/config.json` и его формат не
меняются: платформенные сущности хранятся отдельно, а `PUT /api/config`
по-прежнему работает с конфигурацией.

## Переменные окружения

| Переменная | Компонент | Назначение |
| --- | --- | --- |
| `RM_CONFIG` | CLI/daemon | путь к `config.json` по умолчанию |
| `RM_DATA_DIR` | daemon | каталог для `platform.json` и `backups/` (переопределяет `data` рядом с конфигом) |
| `RM_API` | sidecar | базовый URL демона (по умолчанию `http://127.0.0.1:8787`) |
| `RM_TOKEN` | sidecar | мастер-токен для `/api/bridge/*` (обязателен, задаёт `matter.Manager`) |
| `RM_CONTROL_PORT` | sidecar | порт локального control API на `127.0.0.1` (по умолчанию `8790`) |
| `RM_STORAGE` | sidecar | каталог хранилища Matter (по умолчанию `./data/matter`) |
| `RM_LOG_LEVEL` | sidecar | уровень логов matter.js (`warn` по умолчанию) |

Sidecar запускается супервизором с `RM_API`, `RM_TOKEN`,
`RM_CONTROL_PORT`, `RM_STORAGE`, `RM_LOG_LEVEL`; `matter.controlPort`
передаётся из конфигурации.

## Примеры curl

```sh
# Переменные
BASE=http://127.0.0.1:8787
TOKEN=<мастер-токен из config/web.auth.token или из /api/session>

# 1. Вход в token-режиме
curl -s -X POST "$BASE/api/login" -H 'Content-Type: application/json' \
  -d "{\"token\":\"$TOKEN\"}"

# 2. Обзор с мастер-токеном
curl -s "$BASE/api/platform/overview" -H "Authorization: Bearer $TOKEN"

# 3. Создать API-ключ (admin)
curl -s -X POST "$BASE/api/platform/api-keys" \
  -H "X-Auth-Token: $TOKEN" -H 'Content-Type: application/json' \
  -H 'X-Requested-With: router-matter' \
  -d '{"name":"Viewer Key","role":"viewer"}'

# 4. Чтение с API-ключом (viewer)
KEY=rmk_...
curl -s "$BASE/api/platform/overview" -H "X-API-Key: $KEY"
curl -s "$BASE/api/platform/rooms" -H "Authorization: Bearer $KEY"
curl -s "$BASE/api/platform/relays?api_key=$KEY"

# 5. Мутация (operator/admin); X-Requested-With обязателен для браузерных сценариев,
#    curl без Origin также проходит проверку same-origin
curl -s -X POST "$BASE/api/platform/relays/shelly/relay0/set" \
  -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"on":true}'

# 6. SSE с токеном в query (EventSource не умеет заголовки)
curl -N "$BASE/api/events?token=$TOKEN"

# 7. WebSocket (пример через websocat)
websocat "ws://127.0.0.1:8787/api/ws?token=$TOKEN"
# затем отправить: {"type":"ping","id":1}

# 8. Создать и скачать резервную копию (admin)
curl -s -X POST "$BASE/api/platform/backups" -H "X-Auth-Token: $TOKEN"
curl -s -o backup.tar.gz "$BASE/api/platform/backups/backup-20261221-120000.tar.gz/download" \
  -H "X-Auth-Token: $TOKEN"

# 9. Импорт архива (admin); имя можно задать через ?name= или X-Backup-Name
curl -s -X POST "$BASE/api/platform/backups/import?name=imported.tar.gz" \
  -H "X-Auth-Token: $TOKEN" -H 'Content-Type: application/gzip' \
  --data-binary @backup.tar.gz

# 10. Восстановление
curl -s -X POST "$BASE/api/platform/backups/imported.tar.gz/restore" \
  -H "X-Auth-Token: $TOKEN"

# 11. HTTP-запрос через движок (operator/admin)
curl -s -X POST "$BASE/api/platform/http/request" \
  -H "X-Auth-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"method":"GET","url":"http://127.0.0.1:18999/status","timeoutMs":3000}'

# 12. Прокси Matter Controller (operator/admin)
curl -s "$BASE/api/platform/matter/controller/nodes" -H "X-Auth-Token: $TOKEN"
curl -s -X POST "$BASE/api/platform/matter/controller/discover" \
  -H "X-Auth-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"timeoutMs":15000}'
```

## Веб-панель: навигация и источники данных

Меню: **Обзор**, **Устройства** (Устройства / Комнаты и шаблоны), **Реле и
действия** (Реле / Действия), **Автоматизация** (Автоматизации / Фильтры),
**Состояние** (Система / Сенсоры / Темы состояния), **Интеграции** (Matter ·
мост, Matter · контроллер, HTTP Engine, Сеть), **Инструменты** (Диагностика,
Бэкапы, Плагины, Безопасность, События WebSocket, Обзор платформы),
**Настройки**. Платформенные подвкладки встроены в оболочку панели
(`RMPlatform.renderEmbedded`/`activateEmbedded`) и используют те же
`/api/platform/*` и `/api/ws`, что и отдельная панель платформы.

Компактный «Обзор» (главная) собирает сводку из `GET /api/state` и
read-only статусов подсистем:

- карточки Интернет / Клиенты / Система и «Проблемы системы» — темы `router.*`
  из `GET /api/state`, состояние коллектора (`router.collector.*`), WAN
  (`router.wan.up`, `router.wan.ip`, `router.wan.rx_bps`/`tx_bps`), uptime
  (`router.system.uptime`), нагрузка (`router.system.cpuload`,
  `router.system.mem_used_pct`), предупреждение о перегреве при
  `router.system.temperature_c >= 75` (температура не выводится, если норма);
- карточка «Подключение к Matter» — `GET /api/matter`: статус моста и sidecar,
  `pairingCodes.manualPairingCode` с кнопкой копирования, QR через
  `GET /api/matter/qr.svg` (SVG загружается `fetch` с `X-Auth-Token`/cookie и
  кешируется до смены `qrPairingCode`, чтобы не перерисовывать QR на каждом
  обновлении), кнопки «Открыть окно сопряжения» (`POST /api/matter/commission`),
  «Перезапустить мост» (`POST /api/matter/restart`) и переход в «Интеграции →
  Matter · мост»; при выключенном мосте, ошибке или остановке выводится
  пояснение и доступные действия;
- «Состояние служб»: DNS — `GET /api/platform/network/dns` (`servers`), VPN —
  интерфейсы `wg*/tun*/tap*/ppp*/ovpn*/tailscale*` из
  `GET /api/platform/network/interfaces`, HTTP Engine —
  `GET /api/platform/http/stats`, Matter — `GET /api/matter` и статус sidecar;
  дополнительно проверяется `GET /api/platform/diagnostics/health`.

«Инструменты → Диагностика» дополнительно запрашивает
`GET /api/state/series?topic=router.system.temperature_c` для истории
температуры CPU и показывает карточку «Температура и питание»: текущие значения
`router.system.temperature_c`, `router.system.temperature_body_c` и
`router.system.voltage_v` (или `voltage_mv / 1000`), порог перегрева 75 °C и
статистику min/max/последнее/количество точек. Если данных нет, выводится «нет
данных».

## Ограничения и совместимость

- `config/config.json` и `PUT /api/config` сохраняют обратную совместимость:
  новые сущности платформы не добавляются в `config.json` и не теряются при
  сохранении конфигурации через панель.
- Роли и API-ключи относятся только к `/api/platform/*` и `/api/ws`; обычные
  `/api/*` (состояние, конфиг, действия, устройства) по-прежнему используют
  мастер-токен/сессию администратора и не принимают `rmk_`-ключи.
- Внешние процессы плагинов и команды действий выполняются с правами
  демона (обычно root на роутере). Не давайте недоверенным пользователям
  роль `admin` и не публикуйте панель в интернет.
- Текстовые значения `env` плагинов видны только `admin`; для остальных
  ролей они маскируются в `GET /api/platform/plugins`. История вызовов и
  детали плагинов доступны только `admin`.
- Сетевые утилиты (`ip`, `route`, `arp`, `ping`) могут отсутствовать в
  прошивке; API возвращает честный `available:false`/`error`/`raw`, не
  подменяя результат.
- Ограничения Matter (маппинг `number` по единицам, неподдерживаемые единицы,
  BLE/Thread, IP/mDNS) описаны в разделе
  [Matter Core, Bridge и Controller](#matter-core-bridge-и-controller).
- UI-панель работает без inline-скриптов и inline-стилей при CSP
  `default-src 'self'; img-src 'self' data:; style-src 'self'; script-src
  'self'; connect-src 'self'; frame-ancestors 'none'`. В token-режиме токен
  хранится в `sessionStorage["rm-auth-token"]` и передаётся в
  `X-Auth-Token` (и `?token=` для SSE/WebSocket); в режиме `none` токен не
  хранится; в режиме `password` используется HttpOnly-cookie `rm_session`.
