# hcwebhook-ohs-bridge

Receives the JSON that [HC Webhook](https://github.com/mcnaveen/health-connect-webhook) (an Android app that sends Health Connect data to webhooks) posts, converts it to the line format of [Open Health Sync](https://github.com/soma-intelligence/open-health-sync)'s Health Connect ingest, and uploads it to `POST /v1/ingest/health-connect`.

```
HC Webhook (phone) --JSON--> bridge --gzip NDJSON--> Open Health Sync
```

Open Health Sync accepts Health Connect data only with a user token whose scope is `upload`, and such a token lives at most 24 hours. The bridge holds the tenant API key, mints upload tokens when needed, and caches them, so the phone never has to refresh anything.

## What it converts

| HC Webhook key | OHS `recordType` |
|---|---|
| `steps` | `Steps` |
| `heart_rate` | `HeartRate` (points of one Health Connect record become one record) |
| `heart_rate_variability` | `HeartRateVariabilityRmssd` |
| `resting_heart_rate` | `RestingHeartRate` |
| `oxygen_saturation` | `OxygenSaturation` |
| `respiratory_rate` | `RespiratoryRate` |
| `distance` | `Distance` |
| `active_calories` / `total_calories` | `ActiveCaloriesBurned` / `TotalCaloriesBurned` |
| `weight` | `Weight` |
| `body_temperature` | `BodyTemperature` |
| `blood_pressure` | `BloodPressure` |
| `blood_glucose` | `BloodGlucose` |
| `hydration` | `Hydration` |
| `sleep` | `SleepSession` (stage codes become names) |
| `exercise` | `ExerciseSession` (type codes become names) |
| `deleted` | `Deletion` |

Other keys are counted in the response as `skipped` and not sent.

- Record ids are the Health Connect ids. N-minute aggregate buckets (objects with `avg`), records without an id, and ids that appear more than once in one payload get `<id>#<start>` instead, because Open Health Sync replaces a record whose id is the same and whose start moved. Deletions from HC Webhook do not reach those.
- The day of a part is the local day of the record, from the zone offset in `metadata` or in the time string.
- The batch id is derived from the request body, so a payload HC Webhook sends again uploads the same parts, which Open Health Sync answers as duplicates.

## Responses

| Status | Meaning |
|---|---|
| 200 | every part was accepted: `{"records": n, "parts": n, "skipped": {...}}` |
| 400 | the body is not an HC Webhook JSON payload |
| 502 | Open Health Sync refused a part or could not be reached; HC Webhook keeps the payload and sends it again on the next sync |

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `OHS_URL` | required | base URL of Open Health Sync, e.g. `http://ohs.ohs.svc.cluster.local:8080` |
| `OHS_KEY` | required | tenant API key (`ohs_sk_...`) |
| `OHS_USER` | required | the user id the data belongs to (`ohs admin personal setup` prints it) |
| `LISTEN` | `:8080` | listen address |
| `INGEST_PATH` | `/ingest` | path HC Webhook posts to |
| `MAX_BODY_BYTES` | `33554432` | largest accepted body |

The bridge does not authenticate requests. Put it behind something that does (for example Cloudflare Access with a service token, whose headers HC Webhook can send as custom headers), and do not expose it directly.

## Image

`ghcr.io/aislop-inc/hcwebhook-ohs-bridge` (linux/amd64, linux/arm64), tagged `sha-<commit>` and `main`. Pin a digest.

## Development

```sh
go test ./...
OHS_URL=http://localhost:8080 OHS_KEY=ohs_sk_... OHS_USER=... go run .
```

## License

MIT
