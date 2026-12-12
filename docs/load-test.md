# Scale test

The scale test shows that the whole pipeline works for a big fleet: simulator
data goes through the MQTT broker, the worker, PostgreSQL, the aggregation job
and the alert engine, and then the database is checked.

## Run it

GitHub, Actions, **Load test**, Run workflow. The defaults are 1,000 stations,
30 minutes of data at one sample a minute (30,000 messages) and a required
speed of 100 messages per second. The result is a table on the summary page
of the run; the worker's log is attached to the run as `worker-log`.

## What it checks

| Check | Meaning |
|---|---|
| every message was published | the broker took all of them |
| every record was stored once | duplicates and late messages did not add or lose records |
| throughput | messages per second, from publishing the first message to storing the last record |
| counts of every device | each device has exactly the records its simulated station produced |
| nothing went to the dead-letter table | no message was refused |
| hourly aggregates add up | per device, the samples counted in the hourly aggregates equal the records with a synchronised clock |
| alerts raised | only information |

## Reading the speed

A real fleet of 1,000 stations sending every 15 seconds is about 67 messages
per second, and 10,000 stations about 670. The test runs on a small shared
runner, so a result above the requirement means there is headroom, and a
result below it is a finding to act on (for example by handling several
messages at the same time in the worker).

## Locally

    docker compose -f deploy/compose/docker-compose.yml up -d postgres mosquitto
    # apply the migrations, then:
    go run ./cmd/seed -stations 1000
    go run ./cmd/worker &
    go run ./cmd/loadtest -stations 1000
