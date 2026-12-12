# Push notifications

Push notifications are **off** unless the worker is started with
`TGS_FCM_CREDENTIALS_FILE`, the path of the Firebase service-account key file
(Firebase console, Project settings, Service accounts, Generate new private
key). Keep that file out of the repository; mount it into the worker only.

## Who gets what

| Alert event | Notification |
|---|---|
| raised | yes |
| escalated (warning to critical) | yes, "Getting worse." |
| de-escalated, cleared, acknowledged | no |
| any event of a simulated device | never |
| any event older than 6 hours | no |

The recipients are the devices (push tokens) of the users who hold an active
`farmer` or `station_admin` role for the alert's station. Platform admins and
developers get none.

## Message

Title: `<Severity> alert at <station name>`. Body: `<Metric> is <below|above>
the safe level: <value><unit>`. The data of the message carries `type`,
`event`, `alert_id`, `station_id`, `severity` and `metric` so the app can open
the right screen. It contains no names or e-mail addresses. The text is in
English only for now.

## Delivery

- Every (event, device) pair is a row of `notifications` with its own status (`pending`, `sent`, `failed`) and attempts.
- A temporary failure (the push service is down, quota) is retried after 1, 2, 4, 8 and then 15 minutes, at most 8 attempts. A retry of an alert older than 6 hours is dropped.
- A message the push service refuses for good is marked failed and not retried.
- When the push service says a token is not registered any more (the app was uninstalled), the token is deleted, which also deletes its notifications.
- The push service is asked to keep a message for at most 6 hours while the phone is off.
- Finished notifications are deleted after 30 days.
