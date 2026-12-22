# router-matter

Мост между роутером и экосистемой **Matter**: демон собирает состояние OpenWrt
или Keenetic, отдаёт его в веб-панель, выполняет действия по кнопкам/фильтрам и —
при желании — публикует датчики и переключатели как стандартные Matter-устройства.

Всё ядро — один статический бинарник на Go (6.4 МБ для ARM, 7.3 МБ для MIPS,
без внешних зависимостей). Matter
вынесен в необязательный sidecar на Node.js + [matter.js](https://github.com/matter-js/matter.js):
так решение остаётся лёгким там, где Matter не нужен, и честно совместимым там,
где нужен.

Поверх моста работает **платформа управления Matter Hub** из 14 подсистем:
Matter Core/Bridge/Controller, Device Manager, HTTP Engine, Sensor Engine,
Relay Engine, Automation Engine, Network Manager, Security Manager,
Diagnostics, Backup Manager, Plugin System, REST API и WebSocket. Комнаты,
метаданные, шаблоны, автоматизации, группы реле, плагины и API-ключи хранятся
отдельно в `data/platform.json`, поэтому формат `config/config.json` и
`PUT /api/config` остаются обратно совместимыми. Полное описание API, ролей и
форматов — в [docs/API.md](docs/API.md), план и результаты — в
[docs/PLATFORM_PLAN.md](docs/PLATFORM_PLAN.md).

```
┌─────────────┐   RCI / ubus / proc    ┌─────────────────────────────┐
│  OpenWrt    │◀──────────────────────▶│  router-matter (Go)         │
│  Keenetic   │                        │  коллектор → state topics   │
└─────────────┘                        │  фильтры → действия         │
                                       │  веб-панель :8787           │
                                       │  REST / SSE / WebSocket     │
                                       │  платформа data/platform.*  │
                                       └──────────┬──────────────────┘
                                                  │ loopback + Bearer token
                                       ┌──────────▼──────────────────┐
                                       │  matter-sidecar (Node.js)   │
                                       │  bridge + controller :5540  │
                                       │  контроль :8790, QR/код     │
                                       └─────────────────────────────┘
```

## Возможности

- **Сбор данных** без внешних зависимостей: Keenetic RCI (`http://localhost:79`),
  OpenWrt `ubus`/`iwinfo`/sysfs, универсальный `/proc` для любого Linux.
- **Внешние устройства**: HTTP-опрос и разбор JSON или текста (`\n`, `\t`,
  пробел, свой разделитель); один ответ — несколько датчиков и состояние реле,
  HTTP-управление реле/розетками и публикация в Matter.
- **Единое хранилище тем** (`router.wan.up`, `router.system.temperature_c`,
  `router.clients.count`, `router.wifi.guest_enabled`, …) с историей для графиков.
- **Фильтры**: условия по темам, удержание (`forMs`), пауза (`cooldownMs`),
  последовательности шагов.
- **Действия**: shell, HTTP-запрос, `ubus call`, Keenetic RCI, последовательность.
- **Кнопки** в панели и как momentary-устройства в Matter.
- **Веб-панель** на отдельном порту: тёмная тема, живое обновление по SSE,
  графики, редактор JSON, смена пароля, QR сопряжения Matter.
- **Matter bridge**: датчики температуры/влажности/давления/освещённости,
  контакт, розетка/переключатель, кнопки; **Matter Controller** — discovery,
  commission и decommission узлов через `ServerNode.peers` (IP/mDNS, PASE/CASE).
- **Платформа управления**: обзор 14 подсистем, комнаты и метаданные устройств,
  шаблоны, калибровка сенсоров и история с агрегатами, реле и группы реле,
  автоматизации (состояния и расписание), HTTP Engine с очередями, сетевые
  сведения, диагностика и самотест, резервные копии с SHA-256 и
  восстановлением, внешние плагины.
- **Безопасность платформы**: роли `viewer` / `operator` / `admin`, API-ключи
  `rmk_...` (хранится только SHA-256), журнал событий безопасности.
- **API**: REST `/api/platform/*`, WebSocket `/api/ws`, SSE `/api/events`;
  token-режим входа с `X-Auth-Token` и `?token=`.
- **Кроссплатформенность**: MIPS, ARM, ARM64, x86 — статическая сборка под
  OpenWrt (musl) и Entware.

## Быстрый старт

Нужен Go 1.22+ (для сборки) и Node.js 20+ (только если включаете Matter).

```sh
git clone <repo> router-matter && cd router-matter
go build -trimpath -o router-matter ./cmd/router-matter
./router-matter run
```

Или запустите готовый файл:

- **Windows** — двойной щелчок по `start-server.cmd` (рядом должен быть
  `router-matter.exe`; если его нет, а Go установлен, скрипт соберёт сам);
- **Linux / OpenWrt / Keenetic** — `chmod +x start-server.sh && ./start-server.sh`
  (рядом положите `router-matter` или `router-matter-linux-*` из `dist/`).

Оба скрипта запускают демон в текущем окне и принимают необязательный путь к
конфигу: `start-server.cmd D:\router\config.json` или
`./start-server.sh /etc/router-matter/config.json`.

Первый запуск создаёт `config/config.json` (права 0600). Откройте панель
**http://localhost:8787** — при первом заходе она предложит придумать пароль
администратора (логин по умолчанию `admin`, его можно изменить; пароль — не
короче 8 символов). Позже пароль меняется в «Настройки → Смена пароля»; если
удалить `web.auth.passwordHash` из конфига и перезапустить сервис, панель снова
попросит создать пароль.

Оформление переключается в «Настройки → Оформление»: тёмная, светлая и
промежуточная «Сумерки». Выбор запоминается в браузере; быстрая кнопка с луной
или солнцем — внизу боковой панели.

Поддерживаются три режима входа (`web.auth.mode`): `password` (пароль
администратора и HttpOnly-cookie `rm_session`), `token` (мастер-токен
`web.auth.token`; панель хранит его в `sessionStorage["rm-auth-token"]` и
передаёт в `X-Auth-Token`, а для SSE/WebSocket — в `?token=`) и `none` (без
входа для доверенной локальной сети). В `token`-режиме на экране входа
вводится мастер-токен; в `none` токен не хранится. Подробности — в
[docs/API.md](docs/API.md).

Matter включается отдельно:

```sh
cd matter-sidecar && npm install --omit=dev
```

Нужен Node.js 20 или новее. Каталог `node_modules` не входит в `dist/` —
зависимости ставятся один раз на роутере (на Entware: `opkg install node npm`).
В конфиге `matter.enabled: true`, `matter.mode: "sidecar"`. Пути `sidecarDir` и
`storagePath` относительны каталогу `config.json`, поэтому при стандартной
раскладке (`config/config.json` + `matter-sidecar/` рядом) ничего менять не надо.
Без Node.js демон работает, `matter.enabled: false` просто отключает мост.

Если sidecar раньше падал с `exit status 1`, проверьте, что зависимости
установлены: при их отсутствии демон теперь пишет одну понятную ошибку
(`dependencies are not installed ... npm install --omit=dev`) и не уходит в
бесконечный перезапуск. После установки нажмите «Перезапустить мост» на
вкладке Matter.

## Установка на OpenWrt

1. Скопируйте подходящий бинарник из `dist/` (или соберите `make cross`):

   | Платформа | Файл |
   | --- | --- |
   | MIPS32 LE без FPU (большинство Keenetic, многие TP-Link) | `router-matter-linux-mipsle-softfloat` |
   | MIPS32 BE | `router-matter-linux-mips-softfloat` |
   | ARMv7 (большинство современных роутеров) | `router-matter-linux-armv7` |
   | ARMv6 / ARMv5 | `router-matter-linux-armv6` / `-armv5` |
   | ARM64 | `router-matter-linux-arm64` |
   | x86_64 / i386 | `router-matter-linux-amd64` / `-386` |

   ```sh
   scp dist/router-matter-linux-armv7 root@192.168.1.1:/usr/sbin/router-matter
   ssh root@192.168.1.1 chmod +x /usr/sbin/router-matter
   ```

2. Init-скрипт:

   ```sh
   scp deploy/openwrt/router-matter.init root@192.168.1.1:/etc/init.d/router-matter
   ssh root@192.168.1.1 'chmod +x /etc/init.d/router-matter && /etc/init.d/router-matter enable && /etc/init.d/router-matter start'
   ```

3. Готово: `http://192.168.1.1:8787`, конфиг — `/etc/router-matter/config.json`.
   При первом заходе панель попросит создать пароль администратора.

Для Matter дополнительно скопируйте `matter-sidecar/` (без `node_modules`) в
`/etc/router-matter/matter-sidecar`, установите Node.js и выполните там
`npm install --omit=dev`. Пути в конфиге лучше задать абсолютными:

```json
"matter": { "sidecarDir": "/etc/router-matter/matter-sidecar", "storagePath": "/etc/router-matter/data" }
```

Node.js на роутере с 128 МБ RAM — компромисс: sidecar обычно занимает
80–150 МБ. Если памяти мало, оставьте Matter выключенным или запустите sidecar
на другом компьютере в той же сети, указав в `RM_API` адрес роутера.

Порты: `8787/tcp` — панель, `5540/tcp+udp` — Matter, `5353/udp` — mDNS.
Для сопряжения нужен IPv6 на LAN-интерфейсе (link-local адреса) и одна
L2-сеть с телефоном/хабом.

## Установка на Keenetic (Entware)

```sh
opkg install node 2>/dev/null   # только если нужен Matter
scp dist/router-matter-linux-mipsle-softfloat root@192.168.1.1:/opt/sbin/router-matter
scp deploy/entware/S99router-matter root@192.168.1.1:/opt/etc/init.d/
ssh root@192.168.1.1 'chmod +x /opt/sbin/router-matter /opt/etc/init.d/S99router-matter && /opt/etc/init.d/S99router-matter start'
```

Конфиг: `/opt/etc/router-matter/config.json`, лог:
`/opt/var/log/router-matter.log`, панель: `http://192.168.1.1:8787`.
Пароль к RCI (`router.keenetic.username/password`) — та же учётная запись, что
для веб-интерфейса Keenetic; без неё доступны только локальные sysfs/proc данные.

Для Matter скопируйте sidecar в `/opt/etc/router-matter/matter-sidecar` и
поставьте зависимости: `cd /opt/etc/router-matter/matter-sidecar && npm install --omit=dev`.

## systemd (обычный Linux)

```sh
sudo mkdir -p /opt/router-matter
sudo cp -r router-matter matter-sidecar /opt/router-matter/
sudo cp deploy/systemd/router-matter.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now router-matter
```

## Конфигурация

Файл — JSON. Панель хранит тот же документ; секреты (`passwordHash`, `token`,
пароли) в API маскируются как `***` и при сохранении не затираются.

### Верхний уровень

| Ключ | Значения | Назначение |
| --- | --- | --- |
| `logLevel` | `debug` `info` `warn` `error` | уровень логов |
| `router.platform` | `auto` `openwrt` `keenetic` `generic` | способ сбора |
| `router.pollIntervalSec` | число | период опроса |
| `router.fetchClients` | bool | собирать список клиентов |
| `router.keenetic.url/username/password/timeoutSec` | | RCI |
| `router.openwrt.ubus/iwinfo/thermalZone` | | источники OpenWrt |
| `web.host/port` | | адрес панели |
| `web.auth.mode` | `password` `token` `none` | вход |
| `web.actionsEnabled` | bool | разрешить действия из панели |
| `web.allowRemoteConfig` | bool | менять конфиг не с loopback |
| `matter.enabled/mode` | `sidecar` | включить мост |
| `matter.passcode/discriminator` | 1…99999998 / 0…4095 | сопряжение |
| `matter.port/controlPort` | 5540 / 8790 | Matter / локальное управление |

### Датчики → Matter

```json
{
  "id": "cpu_temp",
  "type": "temperature",
  "name": "CPU temperature",
  "topic": "router.system.temperature_c",
  "unit": "celsius",
  "min": -40, "max": 125,
  "scale": 1, "invert": false,
  "fractionDigits": 1,
  "write": { "action": "guest_wifi", "params": { "value": "{{value|bool10}}" } }
}
```

Типы: `temperature`, `humidity`, `pressure`, `illuminance`, `contact`, `switch`,
`outlet`, `number` (`number` отображается только в панели). `write` превращает
запись/команду Matter в действие (`{"action": "guest_wifi"}`) или в команду
реле внешнего устройства (`{"device": "shelly", "control": "relay0"}`); для
`switch`/`outlet` — включение и выключение.

### Кнопки

```json
{
  "id": "reboot",
  "name": "Reboot router",
  "action": "reboot",
  "icon": "reboot",
  "color": "danger",
  "confirm": true,
  "exposeToMatter": true
}
```

`exposeToMatter` публикует кнопку как momentary OnOff-устройство: нажатие в
Matter запускает действие, через 800 мс состояние возвращается в «выключено».

### Фильтры

```json
{
  "id": "wan_down",
  "name": "WAN is down",
  "enabled": true,
  "when": { "topic": "router.wan.up", "op": "eq", "value": false },
  "forMs": 15000,
  "cooldownMs": 120000,
  "do": [
    { "action": "notify_webhook", "params": { "text": "WAN down" } },
    { "set": { "topic": "router.custom.alert", "value": true } }
  ]
}
```

Операторы: `eq`, `ne`, `gt`, `gte`, `lt`, `lte`, `contains`, `regex`, `exists`,
`changed`. Условие может быть деревом `all` / `any`. Шаг `http` отправляет
запрос напрямую, `set` пишет в хранилище, `action` вызывает действие из
`actions`.

### Действия

```json
{
  "reboot":   { "type": "shell", "command": "reboot", "timeoutMs": 5000 },
  "guest":    { "type": "shell", "command": ["uci", "set", "wireless.guest.disabled={{value|bool10}}"] },
  "notify":   { "type": "http", "method": "POST", "url": "http://127.0.0.1:8080/hook",
                "body": { "topic": "{{topic}}", "value": "{{value|json}}" } },
  "wifi_off": { "type": "ubus", "method": "call", "args": { "path": "network.interface", "method": "down" } },
  "rci":      { "type": "rci", "path": "/rci/show/version" },
  "both":     { "type": "sequence", "steps": [ { "action": "wifi_off" }, { "set": { "topic": "router.custom.done", "value": true } } ] }
}
```

`command` — строка (через `sh -c`) или argv-массив. `timeoutMs`, `env`,
`enabled`, `cliOnly` (недоступно из веб-панели) поддерживаются. В строках
доступны шаблоны: `{{value}}`, `{{prev}}`, `{{topic}}`, `{{params.x}}`,
`{{router.system.temperature_c}}`, `{{now}}`, `{{iso}}` и фильтры `json`,
`bool01`, `bool10`, `not`, `upper`, `lower`, `urlencode`, `shellquote`,
`default:text`, `round:N`, `scale:N`, `int`.

## Внешние устройства (HTTP)

`router-matter` — не только мост для роутера, но и маленький хаб: можно завести
свои устройства, которые опрашиваются по HTTP, превратить ответ в датчики и
управлять реле/розетками. Каждый датчик пишется в тему
`router.ext.<device>.<sensor>`, состояние реле — в `router.ext.<device>.<control>`
(или в свою `topic`); всё это при желании публикуется в Matter через `endpoints`.

```json
"devices": [
  {
    "id": "garage",
    "name": "Датчик в гараже",
    "url": "http://192.168.1.50/api/status",
    "method": "GET",
    "intervalSec": 30,
    "timeoutSec": 5,
    "headers": { "Authorization": "Bearer <token>" },
    "sensors": [
      { "id": "temp", "name": "Температура", "type": "temperature", "unit": "°C",
        "format": "json", "path": "data.sensors[0].value", "fractionDigits": 1 },
      { "id": "hum", "name": "Влажность", "type": "humidity", "unit": "%",
        "format": "json", "path": "data.humidity" }
    ]
  },
  {
    "id": "meter",
    "name": "Счётчик (текстовый ответ)",
    "url": "http://192.168.1.60/status",
    "intervalSec": 60,
    "sensors": [
      { "id": "power", "name": "Мощность", "type": "number", "unit": "кВт",
        "format": "text", "line": 3, "delimiter": "tab", "index": 1 }
    ]
  },
  {
    "id": "shelly",
    "name": "Реле в гараже (Shelly)",
    "url": "http://192.168.1.70/status",
    "intervalSec": 15,
    "sensors": [
      { "id": "temp", "name": "Температура", "type": "temperature", "unit": "°C",
        "format": "json", "path": "ext_temperature.0.tC" }
    ],
    "controls": [
      {
        "id": "relay0",
        "name": "Свет в гараже",
        "type": "switch",
        "read": { "format": "json", "path": "relays.0.ison" },
        "on":  { "url": "/relay/0?turn=on" },
        "off": { "url": "/relay/0?turn=off" }
      }
    ]
  }
]
```

Основные поля:

| Поле | Назначение |
| --- | --- |
| `id`, `name` | идентификатор (`[a-zA-Z0-9._-]`) и подпись |
| `url`, `method` | адрес и `GET`/`POST` |
| `headers`, `body` | заголовки и тело POST |
| `intervalSec` | период опроса, минимум 5 с (по умолчанию 60) |
| `timeoutSec` | таймаут запроса, 1…120 с (по умолчанию 5) |
| `enabled` | `false` отключает опрос |
| `sensors[]` | один ответ — несколько датчиков |
| `controls[]` | реле и розетки: чтение состояния и HTTP-команды включения/выключения |

Датчик (`sensors[]`):

- `format: "json"` — `path` вида `temperature`, `data.items[0].value` или `$.data.value`.
  Числа и строки с числом приводятся к числу, `true/false` — к bool.
- `format: "text"` — `line` (строка, с 1), `delimiter` (`tab`, `space`, `comma`,
  `semicolon`, `pipe`, `newline`, `whole` или свой символ) и `index` (поле с 0).
  Можно указать только `regex` — берётся первая группа.
- `scale`/`offset` — `value * scale + offset`, `min`/`max` — границы,
  `fractionDigits` — округление.
- `type` — один из типов Matter (`temperature`, `humidity`, `pressure`,
  `illuminance`, `contact`, `switch`, `outlet`, `number`).
- `topic` — переопределить тему по умолчанию.

Ответ ограничен 1 МиБ. Устройство может быть только датчиком, только реле или
тем и другим сразу; хотя бы один датчик или реле обязателен.

Реле и розетка (`controls[]`):

- `id`, `name`, `type` — идентификатор, подпись и тип Matter: `switch` или `outlet`.
- `topic` — переопределить тему состояния (по умолчанию
  `router.ext.<device>.<control>`).
- `read` — необязательное описание, как прочитать текущее состояние из того же
  ответа, что и датчики (`format`, `path` или `line`/`delimiter`/`index`/`regex`).
  Значения `ON`/`OFF`, `true`/`false`, `1`/`0` приводятся к bool.
- `on`, `off` — обязательные HTTP-команды включения и выключения:
  - `url` — полный `http(s)://…` или путь от URL опроса (`/relay/0?turn=on`);
  - `method` — `GET` (по умолчанию) или `POST`;
  - `body` — тело запроса для `POST`;
  - `headers` — дополнительные заголовки, перекрывают общие `headers` устройства.
- В `url`, `body` и значениях заголовков работают шаблоны `{{value}}`
  (`true`/`false`), `{{value|bool10}}` (`1`/`0`) и `{{value|onoff}}` (`on`/`off`).
  Например, для Shelly: `"url": "/relay/0?turn={{value|onoff}}"`; для Tasmota:
  `"url": "/cm?cmnd=Power%20{{value|onoff}}"` и `"read": { "path": "POWER" }`.

Состояние реле обновляется при каждом опросе, а успешная команда из панели или
Matter сразу пишет новое значение в тему (следующий опрос уточняет его по
`read`). Ошибки запроса, разбора и команд видны в карточке устройства и в логах
(`devices`).

В панели вкладка **Устройства** позволяет добавить устройство, любое число
датчиков и реле/розеток, проверить статус и значения, включить или выключить
реле кнопкой, а галочка «Опубликовать в Matter» сама создаёт `endpoints` для темы
датчика или реле (для реле — с `write: { "device": "…", "control": "…" }`; при
снятии галочки endpoint удаляется). Форма разбита на секции (основное,
HTTP-запрос, интервал, заголовки/тело, датчики, реле и управление), поля
проверяются на клиенте и на сервере до сохранения, а каждый датчик и реле —
отдельная карточка с подсказками.

## Matter

- Sidecar поднимает `ServerNode` с Aggregator и bridged-устройствами; состояние
  тянет из `GET /api/bridge/state` каждые 1.5 с, команды отправляет в
  `POST /api/bridge/command`. Доступ — только с loopback и по Bearer-токену.
- Панель показывает QR и ручной код; кнопка «Открыть сопряжение» переводит мост
  в commissionable mode.
- Passcode генерируется корректным (диапазон 1…99999998, без запрещённых
  значений), discriminator — случайный.
- `0xFFF1` / `0x8000` — тестовые Vendor/Product ID. Для «настоящего» устройства
  нужны идентификаторы CSA; с тестовыми хабы обычно работают, но помечают
  устройство как development.
- Сопряжение: тот же L2-сегмент, IPv6 на интерфейсе, UDP 5353 не заблокирован.
- Данные сопряжения (ключи, fabrics) лежат в `matter.storagePath`. Удаление
  каталога = factory reset; после смены passcode/discriminator устройство нужно
  сопрячь заново (старые fabrics остаются действительными).
- Ограничения: Matter-кластеры поддерживают только перечисленные типы; запись
  доступна для `switch`/`outlet` (через `write.action` или
  `write.device`/`write.control`) и кнопок. Числовые датчики (`number`) в Matter
  не публикуются.
- **Matter Controller**: sidecar также выступает контроллером (`ServerNode.peers`):
  список узлов, discovery, commissioning по pairing code или
  passcode/discriminator и decommission. Go-прокси `/api/platform/matter/controller/*`
  ходит в локальный control API sidecar `127.0.0.1:<matter.controlPort>`
  (по умолчанию 8790); при остановленном sidecar — `503`, ошибка sidecar — `502`.
  BLE/Thread-транспорты на роутере без адаптеров не поддерживаются и не
  имитируются; `number`-сенсоры в мост не публикуются. Подробнее — в
  [docs/API.md](docs/API.md).

## Платформа управления

Платформенный слой расширяет мост до полноценного хаба. Он не меняет
`config/config.json`: комнаты, метаданные устройств, пользовательские шаблоны,
автоматизации, группы реле, плагины, API-ключи и журнал безопасности лежат в
`data/platform.json` (атомарная запись, резервная копия `.bak`, восстановление
из `.bak` и карантин повреждённого файла). Каталог данных переопределяется
переменной `RM_DATA_DIR`; резервные копии хранятся в соседнем каталоге
`backups/`.

- **Platform storage** — `data/platform.json` со схемой версии 1 и журналом
  предупреждений; `PUT /api/config` по-прежнему работает с `config.json`.
- **Security Manager** — роли `viewer` / `operator` / `admin`, API-ключи
  `rmk_...` (в файле только SHA-256, открытый ключ показывается один раз),
  журнал событий безопасности (до 500 записей), проверка same-origin для
  изменяющих запросов.
- **Matter Core / Bridge / Controller** — супервизор sidecar, динамические
  endpoint-ы, статус/QR/сопряжение и прокси контроллера.
- **Device Manager** — CRUD устройств в `config.json`, комнаты, метаданные
  (драйвер, теги, заметки, избранное), встроенные и пользовательские шаблоны
  с созданием устройства из шаблона.
- **HTTP Engine** — запросы с Basic/Bearer/заголовками, таймаутами, повторами,
  ограничением размера ответа, Stateless-статистикой по хостам и именованными
  очередями заданий.
- **Sensor Engine** — реестр сенсоров, калибровка (`scale`, `offset`, `min`,
  `max`, `fractionDigits`, `unit`, `name`), история с диапазоном, прореживанием
  до `maxPoints` и агрегатами (`min`, `max`, `avg`, `first`, `last`).
- **Relay Engine** — реле/розетки, `set`/`toggle` и группы реле с отчётом по
  каждому участнику.
- **Automation Engine** — триггеры по состоянию (с `forMs` и cooldown) и
  расписанию (`everySec` до 7 суток или `at: "HH:MM"` + дни недели), шаги
  `action`/`http`/`set`, ручной запуск, история и события.
- **Network Manager** — интерфейсы, маршруты, соседи, DNS и ping; отсутствие
  системной утилиты отражается честно (`available:false`/`error`), а не
  подменяется фиктивным результатом.
- **Diagnostics** — health-проверки, системные сведения, журналы, JSON-отчёт и
  самотест.
- **Backup Manager** — `tar.gz` с `manifest.json` (SHA-256), `config/config.json`
  и `platform/platform.json`; создание, список, скачивание, импорт, проверка и
  атомарное восстановление с копией `*.pre-restore-<unixSec>`; лимиты: архив
  ≤ 16 МиБ, файл ≤ 4 МиБ, распакованный объём ≤ 16 МиБ; автоматическая
  ротация хранит 10 последних автоматических копий.
- **Plugin System** — внешние процессы: JSON-payload в stdin, stdout/stderr
  ограничены 64 КиБ, таймаут 100…120000 мс (0 → 10000), окружение `env`,
  `command` строкой (shell) или массивом argv, история вызовов и статистика.
- **REST/WebSocket API** — `/api/platform/*`, SSE `/api/events` и WebSocket
  `/api/ws` (RFC 6455, stdlib): `hello`, события хаба и команды `ping`, `state`,
  `topics` с шаблонами тем `*`/`**`.

### Роли и API-ключи

| Роль | Доступ |
| --- | --- |
| `viewer` | чтение состояния подсистем, истории, диагностики, журнала безопасности, WebSocket |
| `operator` | всё от `viewer` + изменение устройств/комнат/шаблонов/сенсоров, реле и группы, автоматизации, HTTP-запросы, self-test, операции Matter Controller |
| `admin` | всё, включая API-ключи, резервные копии и плагины |

Мастер-токен, парольная сессия и режим `none` дают роль `admin`. API-ключи
принимаются только platform-слоем (`X-API-Key`, `Authorization: Bearer rmk_...`,
`?api_key=rmk_...`, `?token=rmk_...`); заголовок `X-Auth-Token: rmk_...` и
обычные маршруты `/api/*` ключи не принимают. Список плагинов для не-`admin`
маскирует значения `env` как `"***"`. Не давайте роль `admin` и внешние
плагины недоверенным пользователям: процессы выполняются с правами демона.

## Веб-панель

Меню из 8 разделов (порядок фиксирован), у большинства разделов есть подвкладки:

1. **Обзор** — компактная панель мониторинга, отвечает на три вопроса: работает
   ли интернет, всё ли в порядке с роутером, есть ли проблемы, требующие
   внимания. Блоки: «Обзор роутера» + «Система работает» с карточками
   Интернет / Клиенты / Система (uptime), «Ресурсы» (CPU %, RAM %),
   «Интернет-соединение» (WAN IP, входящий/исходящий трафик), «Состояние служб»
   (DNS, VPN, HTTP Engine, Matter) и «Проблемы системы» («Нет новых проблем»
   при норме). Температура на главной появляется только как предупреждение при
   перегреве CPU ≥ 75 °C; больших графиков, журнала событий, списка сенсоров,
   подробного списка соединений и кнопок обновления на главной нет.
2. **Устройства** — «Устройства» (внешние HTTP-устройства, датчики, реле/розетки,
   управление и ручной опрос) и «Комнаты и шаблоны» (комнаты, метаданные
   устройств, шаблоны).
3. **Реле и действия** — «Реле» (реле, розетки и группы) и «Действия» (кнопки с
   подтверждением, результат и длительность).
4. **Автоматизация** — «Автоматизации» (состояния/расписание, запуск и история)
   и «Фильтры» (правила и последние срабатывания).
5. **Состояние** — «Система» (сводка состояния роутера, WAN, клиенты,
   соединения, трафик, темы `router.system.*`/`router.wan.*`/`router.clients.*`
   и кнопка «Опросить сейчас»), «Сенсоры» (все темы, поиск, история) и «Темы
   состояния».
6. **Интеграции** — «Matter · мост» (sidecar, QR, привязка тем, перезапуск),
   «Matter · контроллер» (discovery, commission, decommission), «HTTP Engine»
   и «Сеть» (интерфейсы, маршруты, соседи, DNS, ping).
7. **Инструменты** — «Диагностика» (health, система, журналы, самопроверка,
   отчёт, а также карточка «Температура и питание»: температура CPU и корпуса,
   напряжение питания, история температуры CPU и статистика), «Бэкапы»,
   «Плагины», «Безопасность» (API-ключи и журнал), «События WebSocket» и «Обзор
   платформы» (14 подсистем).
8. **Настройки** — смена пароля, тема оформления, быстрые параметры, полный
   JSON-редактор.

Кнопки мутаций скрываются по роли (`viewer` только читает, `operator` не видит
admin-only разделов, `admin` видит всё). Интерфейс без внешних CDN и
inline-скриптов/стилей (CSP `script-src 'self'; style-src 'self'`), адаптивен от
телефона до широкого монитора. Три темы — тёмная, «Сумерки» и светлая —
применяются без перезагрузки и сохраняются в `localStorage`. Платформенные
разделы встроены в оболочку панели (`app.js` + `platform.js` + `platform.css`).

Иконки — Lucide, встроенные в `index.html` как SVG-спрайт (`<symbol id="i-…">`),
поэтому панель работает офлайн и не нарушает CSP. В HTML используется
`<svg class="ico"><use href="#i-refresh-cw"></use></svg>`, в JS — helper
`icon("refresh-cw")`. Чтобы добавить иконку, скопируйте path из
[lucide.dev](https://lucide.dev) в новый `<symbol>` с `viewBox="0 0 24 24"`;
обводка задаётся в CSS (`.ico { stroke: currentColor; stroke-width: 1.75 }`).

### Скриншоты

| Тёмная | Сумерки | Светлая |
| --- | --- | --- |
| ![Тёмная тема](docs/screenshots/theme-dark.png) | ![Сумерки](docs/screenshots/theme-dim.png) | ![Светлая тема](docs/screenshots/theme-light.png) |

Ещё: [настройки и выбор темы](docs/screenshots/settings-theme.png),
[внешние устройства](docs/screenshots/tab-devices.png),
[форма устройства](docs/screenshots/devices-form.png),
[первый запуск](docs/screenshots/first-run.png),
[мобильная версия 390 px](docs/screenshots/mobile-390.png),
[мобильная версия 320 px](docs/screenshots/mobile-320.png),
[датчики на телефоне](docs/screenshots/mobile-topics.png),
[устройства на телефоне](docs/screenshots/mobile-devices.png).

## CLI

```sh
router-matter run [-config path]          # демон (по умолчанию config/config.json)
router-matter action <id> [-config path]  # выполнить действие
router-matter state [topic] [-config path]# опросить и напечатать состояние
router-matter config validate [-config path]
router-matter password [new] [-config path]
router-matter version
```

Переменная `RM_CONFIG` задаёт путь к конфигу по умолчанию.

## API

- `GET /api/health` — без авторизации.
- `GET /api/session` — состояние входа, `passwordSet` и `setupRequired`.
- `POST /api/login` — вход: `{"username","password"}` в режиме `password`,
  `{"token":"..."}` в режиме `token`; `POST /api/logout` завершает сессию.
- `POST /api/setup` — создать пароль администратора (только пока он не задан).
- `GET /api/state`, `/api/config`, `/api/matter`, `/api/matter/qr.svg` — сессия или токен.
- `GET /api/devices` — внешние устройства и статус последнего опроса.
- `POST /api/devices/<id>/poll` — опросить устройство сейчас.
- `POST /api/devices/<id>/controls/<control>` — включить/выключить реле,
  тело `{"value": true|false}` (требует `X-Requested-With: router-matter`).
- `POST /api/actions/<id>`, `PUT /api/config` — требуют `X-Requested-With: router-matter` (CSRF).
- `GET /api/events` — SSE (в token-режиме `?token=<мастер-токен>`).
- `/api/bridge/config|state|command` — только Bearer-токен, для sidecar.
- `/api/platform/*` — платформа: обзор, безопасность и API-ключи, устройства,
  комнаты, шаблоны, сенсоры и история, реле и группы, автоматизации, HTTP
  Engine, сеть, диагностика, резервные копии, плагины и Matter Controller;
  доступ по ролям `viewer`/`operator`/`admin` (см. таблицу выше).
- `GET /api/ws` — WebSocket платформы (`hello`, события, `ping`/`state`/`topics`);
  аутентификация мастер-токеном, API-ключом (`?token=rmk_...`/`?api_key=`) или
  сессией.

Полная спецификация запросов/ответов, коды ошибок, формат `data/platform.json`,
переменные окружения и примеры curl — в [docs/API.md](docs/API.md). В
token-режиме панель хранит мастер-токен только в `sessionStorage` и передаёт
его в `X-Auth-Token`; API-ключи `rmk_...` предназначены только для
`/api/platform/*` и `/api/ws`.

## Безопасность

- Пароль — PBKDF2-SHA256, 120 000 итераций; сессии в памяти, HttpOnly-cookie,
  12 часов; ограничение попыток входа и установки пароля.
- Пока пароль не задан, порт 8787 открыт для его создания: делайте первый вход
  из локальной сети и не публикуйте панель в интернет до настройки.
- API-токен генерируется автоматически; сравнение constant-time. В
  token-режиме вход возможен по мастер-токену, который не хранится в
  `localStorage` и не попадает в inline-код (CSP `script-src 'self'`).
- Роли RBAC: `viewer` только читает, `operator` изменяет конфигурацию и
  управляет устройствами, `admin` дополнительно управляет API-ключами,
  резервными копиями и плагинами. Недостаток роли — `403` и событие
  `access_denied` в журнале безопасности.
- API-ключи `rmk_...` хранятся в `data/platform.json` только как SHA-256;
  открытый ключ показывается один раз. Отозванный/истёкший ключ отклоняется с
  `401`. Значения `env` плагинов маскируются для не-`admin`.
- CSP, `frame-ancestors 'none'`, `nosniff`, `no-referrer`; изменяющие запросы
  `/api/platform/*` и `/api/*` защищены проверкой same-origin/CSRF.
- Резервные копии: архив ≤ 16 МиБ, файл ≤ 4 МиБ, распакованный объём ≤ 16 МиБ;
  импорт проверяет gzip/tar, белый список записей, манифест и SHA-256.
- Плагины — внешние процессы с правами демона (обычно root на роутере);
  stdin получает JSON, stdout/stderr ограничены 64 КиБ, таймаут 100…120000 мс.
- Действия выполняются от root — панель эквивалентна root-доступу. Не
  публикуйте порт 8787 в интернет; для внешнего доступа — VPN.
- `allowRemoteConfig: false` разрешает менять конфиг только с loopback.
- Заголовки внешних устройств (например, `Authorization`) хранятся в конфиге
  открыто и не маскируются в API — не давайте панели доступ к чужим секретам
  и держите файл конфигурации с правами `0600`.
- URL внешних устройств может указывать на localhost или внутреннюю сеть, поэтому
  добавлять устройства должен только администратор роутера.

## Сборка

```sh
make build      # локальный бинарник
make test vet   # тесты и статический анализ
make cross      # dist/ для всех роутерных целей + SHA256SUMS
make sidecar    # npm install для Matter sidecar
make version    # версия (CHANNEL=dev|rc|release, по умолчанию release)
```

Дополнительно перед релизом:

```sh
gofmt -l internal cmd
go vet ./...
go test ./... -count=1
node --check matter-sidecar/index.js
node --check internal/web/public/platform.js
```

Кросс-сборка: `CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w"`, поэтому
бинарники статические и воспроизводимые. Цели: `amd64`, `386`, `arm64`,
`armv7`, `armv6`, `armv5`, `mipsle`/`mips` (softfloat), `mips64le`, `mips64`.

### Сборка на GitHub (dev и release)

Workflow `.github/workflows/build.yml` запускается на `push` в любую ветку,
на теги `v*` и числовые (`1.2.3`), на `pull_request` и вручную
(`workflow_dispatch`). Он выполняет проверки (`go vet`, `go test`,
`node --check`, синтаксис shell-скриптов), собирает Windows `amd64` и все
10 Linux-целей, загружает артефакты (хранение 14 дней) и для релиза создаёт
GitHub Release с бинарниками и `SHA256SUMS`.

Канал и версия определяются автоматически (`scripts/version.sh`):

| Событие / ветка | Канал | Версия |
| --- | --- | --- |
| тег `v1.2.3`, `1.2.3` | `release` | `1.2.3` + GitHub Release |
| тег `v1.2.3-rc.1` | `release` (prerelease) | `1.2.3-rc.1` |
| ветка `release`, `release/*`, `rc`, `rc/*` | `rc` | `<base>-rc.<run>.<sha>` (артефакты) |
| `dev` и любые другие ветки / PR | `dev` | `<base>-dev.<run>.<sha>` (артефакты) |

Ручной запуск (`workflow_dispatch`) позволяет выбрать канал `auto`, `dev`,
`rc` или `release` и указать версию/тег. Для `release`/`rc` на ветке
версия обязательна — будет создан GitHub Release (prerelease для версий с
`-`, например `1.2.3-rc.1`) с тегом `v<версия>`; повторный запуск с тем же
тегом обновляет релиз и перезаписывает его файлы.

Базой для `dev`/`rc` служит последний git-тег, иначе `VERSION` (файл в корне,
по умолчанию `0.1.0`). Нормирование release-версий к SemVer 2.0.0:

- префиксы `refs/tags/`, `refs/heads/` и ведущая `v`/`V` перед цифрой
  отбрасываются (`v1.2` → `1.2.0`, `v1` → `1.0.0`);
- недостающие minor/patch дополняются нулями, ведущие нули в числах
  убираются (`01.002.0003` → `1.2.3`);
- `_` в prerelease/build заменяется на разделитель `.` (`v1.2.3-rc_01` →
  `1.2.3-rc.1`), недопустимые символы — на `-`, пустые идентификаторы
  отбрасываются, ведущие нули числовых prerelease-идентификаторов убираются
  (`1.2.3-01` → `1.2.3-1`);
- некорректная версия (например `v1.2.3.4` или `foo`) завершает сборку
  ошибкой;
- нормализованная версия подставляется в бинарник через
  `-X router-matter/internal/app.Version=...` и отображается в панели,
  `router-matter version`, health/диагностике и метаданных бэкапов.

Локально версию можно проверить или передать вручную:

```sh
sh scripts/version.sh --channel release --version v1.2.3-rc_01  # 1.2.3-rc.1
sh scripts/version.sh --channel dev --version v1.2.3 --sha abcdef1 --run 42
VERSION=1.2.3 make cross
```

## Структура

```
cmd/router-matter/      точка входа и CLI
internal/collect/       Keenetic RCI, OpenWrt ubus, generic /proc
internal/config/        схема и валидация config.json
internal/devices/       внешние HTTP-устройства: опрос и разбор JSON/текста
internal/state/         хранилище тем, история, запросы серий и шаблоны тем
internal/filters/       правила
internal/actions/       shell/http/ubus/rci/sequence
internal/template/      шаблоны {{...}}
internal/web/           панель, REST/WebSocket/SSE, auth, RBAC, прокси платформы
internal/web/public/    index.html, app.js, platform.js, platform.css, стили/темы
internal/matter/        супервизор sidecar и прокси control API
internal/platform/      data/platform.json: комнаты, метаданные, шаблоны, ключи
internal/httpengine/    HTTP-клиент: повторы, таймауты, статистика, очереди
internal/sensors/       реестр, калибровка и история сенсоров
internal/relays/        реле, розетки и группы реле
internal/automation/    триггеры состояния/расписания, запуск и история
internal/netmgr/        интерфейсы, маршруты, соседи, DNS, ping
internal/backup/        tar.gz + manifest SHA-256, импорт, восстановление
internal/plugins/       внешние процессы-плагины и история вызовов
internal/diagnostics/   health, system, logs, отчёт, самотест
internal/logging/       логи демона
internal/app/           сборка и жизненный цикл приложения
matter-sidecar/         Matter bridge + controller (Node.js + matter.js)
data/platform.json      данные платформы (создаётся при запуске)
data/backups/           резервные копии платформы
deploy/                 init-скрипты OpenWrt/Entware, systemd
docs/API.md             полная документация API, WS, ролей и хранилища
docs/PLATFORM_PLAN.md   план и сводка реализации платформы
VERSION                 базовая версия для локальной сборки (0.1.0)
scripts/build.sh        кросс-сборка
scripts/version.sh      нормирование версии и каналов dev/rc/release
.github/workflows/build.yml  CI: проверки, сборка dev/release, GitHub Release
```
