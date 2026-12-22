# Retrofit Sensor Kit Dashboard

Makes machines visible that have no controller, or one that nobody can read. A few sensors on the outside, such as
a current clamp, light sensors on the stack light, a vibration sensor or a counter, send their values. The
application finds out when the machine works, stands or is off, and asks the operator why it stopped.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run
through its pages, forms and API with made-up readings, and by unit tests for the states, gaps, counters,
taught limits, moved kits, energy, planned time and logger files. It was not tested with real sensors, with a real
wireless kit or on real machines. It has not been used in production.

## Features

- **States from the outside:** working, on without working, off, fault and no data. Current, vibration, lamps and
  counters can be combined, and each sensor says whether it decides.
- **Teach instead of guess:** watch the machine, enter when it was off, on and working, and the limits are proposed. If a
  sensor shows the same in two states, you are told so before you trust it.
- **Changed limits apply to the past, too.** Stored readings are evaluated again, and the reasons that operators gave stay
  with their stops.
- **Stops with reasons:** large buttons for a tablet at the machine. Only stops in the planned time that are long enough need one.
- **Counting:** parts from strokes or pulses. Pulses from a time without connection are not lost, a restart of
  the kit is noticed, and impossible jumps do not count. Compare with parts counted by hand and take over the right factor.
- **The hour meter that the machine never had,** with a service interval in running hours.
- **Kits that watch themselves:** silent kits, broken cables, missing and stuck sensors, and a forecast of when a battery is empty.
- **Kits move** from machine to machine. Data stays with the machine, limits must be taught again.
- Timeline and curves by day, used time, pace, estimated energy, reasons by lost time, CSV exports, JSON API and
  files from data loggers.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later. There are no other dependencies.

    go run .

Open http://127.0.0.1:8045. On the first start, the console prints a setup code for creating the
administrator.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ADDR` | `127.0.0.1:8045` | Address to listen on. Use `0.0.0.0:8045` so that kits in the network can reach it |
| `DATA_DIR` | `data` | Folder for all data |
| `TLS_CERT`, `TLS_KEY` | empty | Certificate files for HTTPS |
| `COOKIE_SECURE` | empty | Set to `true` behind an HTTPS proxy |

Run the unit tests with `go test ./...`

## Set up

1. Mount the sensors on the outside. **Work inside a cabinet, also placing a clamp around a cable, is work for a
   qualified electrician with the machine isolated.** Do not connect anything to safety circuits.
2. Add the machine with its planned hours, and the kit with the interval in which it sends.
3. Create an API token with the role of a machine operator for the kit and let it send. Its page lists the names of the
   values that arrive. Add a sensor for each one you need.
4. Put the kit on the machine, watch the machine and save three lessons: off, on without working, working.
5. Use the proposed limits and look at the timeline of the first day together with the operator.
6. Count at least 20 parts by hand and compare.

A clamp on the main supply often cannot tell working from idle, because pumps and fans run all the time. The
cable of the main spindle motor is usually the better place.

## Rules and formulas

- State of a reading: a lit red lamp means fault. Otherwise a lit green lamp, a current or vibration at its limit for working,
  or a new pulse means working. Otherwise a current below its limit for on means off, unless the yellow lamp is lit.
  Everything else is on without working.
- A value must fall 5 % below a limit to count as below it. A new state must last the time set in the kit. It then
  counts from its first reading.
- Without readings for three intervals, but at least 60 seconds, the state is unknown from one interval after the last
  reading on.
- Taught limit = middle between the value that 95 % of the readings in the lower state stay below and the value
  that 95 % in the upper state stay above. If there is no room between them, no limit is proposed.
- Used = working time ÷ planned time with data. Data = planned time with data ÷ planned time since the first reading.
- Pace = parts × target seconds ÷ working time.
- Power = √3 × voltage × current × power factor for three phases, without √3 for one phase. The first current
  sensor of the kit counts.
- Battery: straight line through the lowest voltage of each of the last 30 days, at least five days with data.
- Parts and energy stay as they were counted when a factor or limit is changed later.
- Sums are kept by half hour in UTC and shown in local time.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Dashboard | `/dashboard` | Viewer |
| Stops | `/stops` | Viewer |
| Machines | `/machines` | Viewer |
| Sensor kits | `/kits` | Viewer |
| Reports | `/reports` | Viewer |
| Load a logger file | `/import` | Maintenance engineer |
| Settings | `/settings` | Maintenance engineer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
| --- | --- |
| Viewer | Read everything |
| Machine operator | Also give reasons for stops and compare the counter with parts counted by hand. Kits use this role, too |
| Maintenance engineer | Also manage machines, kits and sensors, teach, use factors, note services, load files, settings |
| Administrator | Also manage users, API tokens, the audit trail and backups |

## API

An administrator creates tokens under "API tokens". A kit needs a token of a machine operator.

    BASE=http://127.0.0.1:8045/api/v1
    AUTH="Authorization: Bearer TOKEN"

    # one or more readings; battery in V and signal in dBm are optional
    curl -X POST $BASE/readings -H "$AUTH" -d '{"kit":"K-01","battery":3.92,"signal":-61,"readings":[
      {"ago":20,"values":{"amps":8.7,"strokes":1201}},
      {"ago":10,"values":{"amps":8.9,"strokes":1202}}]}'
    # {"accepted":2,"skipped":0,"unknown":[],"state":"run"}

    # what all machines do, the states of a day, and what needs attention
    curl -H "$AUTH" "$BASE/machines"
    curl -H "$AUTH" "$BASE/states?machine=LATHE-4&day=2026-12-22"
    curl -H "$AUTH" "$BASE/alarms"

`ago` is the age of a reading in seconds, for kits without a clock. Kits with a clock send `at`, such as
`"at":"2026-12-22T06:00:10Z"`. A single reading without both counts as now. If the answer does not arrive, a message
with `at` can be sent again without harm. A kit that uses `ago` must work out the age again before it repeats a message.
Readings must arrive in the order of their time; older ones are skipped.

- Counters send the total since the start of the kit, not the difference.
- Lamps send 0 or 1. Send a blinking lamp as 1, or the state flickers.
- Send the effective value of the current, not single samples of the wave.
- Read every 5 to 60 seconds and send up to 5,000 readings in one message. Sending once a minute saves battery.

The states are `run`, `idle`, `off`, `alarm` and `none`.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/readings` | Machine operator |
| GET | `/api/v1/machines` | Viewer |
| GET | `/api/v1/states` | Viewer |
| GET | `/api/v1/alarms` | Viewer |
<!-- /endpoints -->

## Limits

- There is no firmware for a kit here. Any device that can send JSON over HTTP works, or a data logger with CSV files.
- MQTT, LoRaWAN and Modbus are not included. A small bridge must turn them into the message above.
- The state is a conclusion from a few sensors. A machine that runs without cutting looks as if it works when the
  current hardly differs.
- The energy is an estimate from one conductor with a fixed power factor. It is not suited for billing.
- Used time is not OEE, because the quality of the parts is not known.
- Vibration is used only to tell whether the machine works. This is not a condition diagnosis of bearings.
- Data of all machines is held in memory. It is meant for a workshop with some dozens of machines, not for hundreds. Readings are kept
  for 14 days, which you can change. In time zones that are not a full or half hour from UTC, day limits are up to 15 minutes off.
- The program sends no emails or messages. Ask the address for alarms from your monitoring system.
- This is information about production. Never use it to decide whether a machine is safe to touch.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
