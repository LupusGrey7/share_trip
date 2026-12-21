# Share Trip Service — Project Context 

## What is it
Это приложение, которое обрабатывает поездки в Такси.
Состоит из нескольких компонентов:
1. Share Trip Service(этот проект, app1)
tech stack: Golang / goose / postgreSQL / Kafka 

 - принимает данные из REST API проводит обработку(прием заказа, поиск заказа, обновление и тд)
 - возвращает быстрай ответ чтобы не задерживать потоки;
 - дает возможность проверить status или создать транзакцию;
2. Share Trip Notification Service(app2)
tech stack: Golang / goose / postgreSQL / Kafka , stack 

 - принимает данные из Кафка о поезках и уведомления и проводит оповещение сторон;

3. Share Trip Contract Service(app 3)
 tech stack: Golang / goose / postgreSQL / Kafka 


4. Analytics Service (app4, обновляет статистику)
tech stack: Golang / goose / postgreSQL / Kafka 

5. Audit Service(app5, запишет действие)
tech stack: Golang / goose / postgreSQL / Kafka 


---

## Tech Stack
- **Backend:** Go 1.25 (сервисы на Go — отдельные модули)
- **Build:** Go
- **DB:** PostgreSQL, миграции через Goose
- **Tests:** Test
- **CI:** GitHub Actions
- **Контейнеризация:** Docker + docker-compose для локального окружения (deploy/)

### Description
chapter on construction

### build
chapter on construction

## Quick start
- Make
 for start build or start test etc
open terminal and 

```powershell
# 1) Postgres
make deploy

# 2) Migrations
make migrate-up

# 3) API on the host (loads .env.dev)
make run
```

Smoke check:

```powershell
curl http://127.0.0.1:8080/ready
```

```bash
make help
```
Also, you can select and specify a command separately, for example
for run all test files
```bash
# start on all test
make test
```
or 
run go format
```bash
make fmt
```

---

### Порты и URL

| Что | URL / host:port |
|-----|-----------------|
| **ShareTrip API** | http://localhost:8080 |
| **ShareTrip ready** | http://localhost:8080/ready |
| **ShareTrip metrics** | http://localhost:8080/metrics |
| **Contract API** (внешний сервис) | http://localhost:8082 — env `CONTRACT_SERVICE_URL` |
| **Contract availability** | `GET /api/v2/companies/{companyId}/services/{serviceCode}/availability` |
| **Jaeger UI** | http://localhost:16686 |
| **OTEL Collector** (экспорт с хоста) | `localhost:4319` (HTTP OTLP → Jaeger) |
| **ShareTrip PostgreSQL** | `localhost:6543` |
| **Keycloak** | http://localhost:8087 (realm: `/realms/sharetrip`) |
| **Grafana** | http://localhost:3000 (`admin` / `admin`) |
| **Prometheus** | http://localhost:9090 |
| **Kafka broker** (с хоста) | `localhost:9092` |
| **Kafka UI** (Kafdrop) | http://localhost:9000 |
| **Loki** | http://localhost:3100 |
| **postgres_exporter** | http://localhost:9187/metrics |

Инфра: `make up` / `make down` → `deploy/docker-compose.yml`.

### Конфигурация runtime (ENV) — анти–config drift

Код **один** для local / stage / prod. Меняются только значения ENV.  
Приложение читает `os.Getenv` → `config.LoadAppConfig()` и **падает на старте**, если обязательное пусто. Секреты в лог не пишутся.

| Откуда ENV | Когда |
|------------|--------|
| Файл `.env` + `godotenv` | `make run` / IDE (локально) |
| ConfigMap + Secret → `envFrom` | Kubernetes (`deploy/k8s/`) |
| Vault / external secrets | prod (курс: достаточно K8s Secret) |

**Одинаковые имена** ключей везде. Разные только значения (например `localhost` vs DNS в кластере).

#### Обязательные (fail-fast)

| ENV | Пример local | В K8s |
|-----|--------------|-------|
| `DATABASE_DSN` | `postgres://…@localhost:6543/share_trip?sslmode=disable` | **Secret** |
| `CONTRACT_SERVICE_URL` | `http://localhost:8082` | ConfigMap |
| `KAFKA_BROKERS` | `localhost:9092` | ConfigMap |
| `KEYCLOAK_ISSUER` | `http://localhost:8087/realms/sharetrip` | ConfigMap |
| `KEYCLOAK_CLIENT_ID` | `sharetrip-api` | ConfigMap |
| `KEYCLOAK_CLIENT_SECRET` | (из Keycloak admin) | **Secret** |

#### Опциональные (есть дефолт в коде)

| ENV | Дефолт | В K8s |
|-----|--------|-------|
| `HTTP_PORT` | `8080` | ConfigMap |
| `KAFKA_TOPIC_TRIP_EVENTS` | `trip.events` | ConfigMap |
| `REQUEST_TIMEOUT_MS` | `1500` | ConfigMap |
| `RETRY_ATTEMPTS` | `2` | ConfigMap |
| `OUTBOX_POLL_INTERVAL_MS` | `1000` | ConfigMap |
| `OUTBOX_BATCH_SIZE` | `50` | ConfigMap |

Манифесты ShareTrip: `deploy/k8s/` (`*-config.yaml`, `*-secret.example.yaml`, Deployment, Service).  
Реальные секреты — только локальный `sharetrip-secret.yaml` (не в git).

`DB_HOST` / `DB_USER` / … — для `make migrate` / goose, **не** для `LoadAppConfig` (там один `DATABASE_DSN`).

Contract / Notification — отдельные репозитории; их k8s-манифесты — этап D в конце задачи.

### HTTP API ShareTrip Service

Базовый префикс: `/api/v2/trip`. Маршруты `trip/*` защищены Keycloak (Bearer + роль `client`).

```text
GET    /ready
GET    /metrics

GET    /api/v2/trip/:tripId
POST   /api/v2/trip/createTripDraft
PATCH  /api/v2/trip/moveTripDraft-ToPublish/:tripId
PATCH  /api/v2/trip/moveTripPublished-ToStarted/:tripId/company/:companyId/service/:serviceCode
```

Smoke после `make run`:

```powershell
curl http://127.0.0.1:8080/ready
```

Keycloak: Bearer JWT + роль `client` для маршрутов `trip/*` (см. таблицу портов выше).

### Трейсинг в Jaeger (ShareTrip)

| Endpoint | Spans в Jaeger |
|----------|----------------|
| `POST /api/v2/trip/createTripDraft` | ✅ handler → service → usecase → repository → `DB.Transaction` |
| `GET /api/v2/trip/:tripId` | ✅ полная цепочка |
| `PATCH /api/v2/trip/moveTripDraft-ToPublish/:tripId` | ✅ полная цепочка (+ outbox в tx) |
| `PATCH /api/v2/trip/moveTripPublished-ToStarted/...` | ✅ handler → Contract check → service → usecase → repository |
| `GET /ready` | ❌ |
| `GET /metrics` | ❌ |

В Jaeger выбери сервис **`share-trip`** (не `trip-api`, не `sharetrip-contract`).  
UI: http://localhost:16686 → Service `share-trip` → Find Traces.

### Grafana — дашборды (что / где / зачем)

UI: http://localhost:3000 → папка **`Share_Trip`** (автозагрузка из `deploy/grafana/dashboards_files/`).

| Дашборд | Файл | Зачем |
|---------|------|--------|
| **HTTP Status Codes** | `http_status_codes_go.json` | **Коды ответа**: error rate %, 2xx/4xx/5xx, top failing endpoints |
| Process Metrics | `app_metrics_go.json` | HTTP RPS/latency + бизнес trip (create/publish) + repository |
| Runtime Go | `runtime_go.json` | goroutines, heap, GC, CPU |
| PostgreSQL | `postgresql_go.json` | БД: up, connections, commits/rollbacks |

`app_metrics_go` показывает `status` в одной панели RPS.  
`http_status_codes_go.json` — дашборд по кодам ответа; для ревью 4xx/5xx открывай в Grafana **HTTP Status Codes**.

---
### Как расследовать: "уведомление не пришло"
#TO DO 15\10\26

---
### Надёжная доставка TripPublished (outbox)

`PATCH .../moveTripDraft-ToPublish` в **одной TX**: trip → `published` + строка в `outbox_events` (`status=pending`). Ответ **200** не ждёт Kafka.

Фоновый **outbox publisher** (горутина + ticker, env `OUTBOX_POLL_INTERVAL_MS` / `OUTBOX_BATCH_SIZE`):
`SELECT pending … FOR UPDATE SKIP LOCKED` → Produce в topic `trip.events` → `sent` / при ошибке `attempts++`, `last_error`.

Kafka producer живёт только у publisher, не у HTTP handler.

| Таблица / topic | Роль |
|----------------|------|
| `outbox_events` | pending → sent (или failed после лимита попыток) |
| `trip.events` | envelope TripPublished (`event_id` = `outbox_events.id`) |

Inbox / идемпотентность consumer — в сервисе Notification (отдельный репозиторий).
