# Hardware sensors (`system/sensors`)

`system/sensors` is a read-only system plugin that reports the hardware
sensors the Linux kernel exposes through hwmon: chip names such as `coretemp`,
`k10temp`, `nvme`, `amdgpu`, a PSU or a chassis fan controller, and their
temperature, fan, voltage, power and current readings with the thresholds and
alarm flags the chip publishes. It never writes a sysfs attribute, changes a
fan curve or resets an alarm, and it declares no mutation action.

## Data sources

The plugin runs exactly these fixed commands over the host connection:

| Purpose | Command |
| --- | --- |
| Probe | `test -d /sys/class/hwmon` |
| Read | `find -L /sys/class/hwmon -maxdepth 2 -type f \( -name 'name' -o -name 'temp*' -o -name 'fan*' -o -name 'in*' -o -name 'power*' -o -name 'curr*' \) 2>/dev/null \| sort \| while IFS= read -r f; do printf '%s\t%s\n' "$f" "$(cat "$f" 2>/dev/null)"; done` |

The read prints one `<path>\t<value>` line per attribute file. `name` names the
chip; `<kind><n>_input` is a sensor and `<kind><n>_{label,max,crit,min,alarm}`
are its attributes. Reading sysfs needs **no package, no elevation and no
root**: hwmon is kernel-provided and world-readable. Nothing read from the
host is ever interpolated into a command; the strings above are constants.

## Payload

`Read` returns `State`:

```json
{
  "source": "hwmon",
  "chips": [
    {
      "name": "coretemp",
      "path": "/sys/class/hwmon/hwmon0",
      "sensors": [
        {"kind": "temperature", "label": "Package id 0", "value": 45, "unit": "°C", "max": 80, "crit": 100, "status": "ok", "path": "/sys/class/hwmon/hwmon0/temp1_input"}
      ]
    }
  ],
  "summary": {"chips": 1, "sensors": 1, "temperatures": 1, "fans": 0, "voltages": 0, "powers": 0, "currents": 0, "critical": 0, "warning": 0, "maxTemperature": 45, "hottestSensor": "coretemp Package id 0", "truncated": false}
}
```

`chips` is always present as `[]` and every `sensors` is `[]`, never `null`.
`warnings` is omitted when empty.

## Units and scaling

Sysfs values are integers in fixed units; they are scaled once when parsed and
the thresholds are scaled the same way:

| hwmon prefix | kind | raw unit | divisor | reported unit |
| --- | --- | --- | --- | --- |
| `temp` | `temperature` | millidegrees Celsius | 1000 | `°C` |
| `fan` | `fan` | RPM | 1 | `RPM` |
| `in` | `voltage` | millivolts | 1000 | `V` |
| `power` | `power` | microwatts | 1e6 | `W` |
| `curr` | `current` | milliamps | 1000 | `A` |

A zero `max`, `crit` or `min` means the chip did not publish that threshold.

## Status semantics

| kind | critical | warning | ok |
| --- | --- | --- | --- |
| temperature | `alarm` set, or `crit > 0` and value ≥ crit | `max > 0` and value ≥ max | otherwise |
| fan, voltage, power, current | never | `alarm` set | otherwise |

Only `input`, `label`, `max`, `crit`, `min` and `alarm` are consumed; other
attributes a chip exposes (for example `crit_alarm`, `emergency` or `average`)
are ignored silently rather than invented into a reading.

## Parsing, ordering and cap

- A chip is named by its `name` file, or after its directory (`hwmon1`) when
  the file is missing.
- A `<kind><n>_input` value that is not numeric drops that sensor. A numeric
  attribute that does not parse is ignored. Both are counted in one
  `skipped N malformed hwmon readings` warning.
- Rows are sorted by status rank (critical, warning, ok), then kind, then value
  descending, then chip, label and path.
- At most 512 sensors are returned, with one truncation warning when more were
  found. `summary` is counted over every sensor before the cap, so
  `summary.truncated`, `maxTemperature`, `hottestSensor` and the `critical` /
  `warning` severity counts still describe the whole host.
- `hottestSensor` is the highest temperature's `chip label`, or its path when
  the sensor has no label.

## Limits and failure handling

- A failed read command is a warning carrying its error text and returns an
  honest empty payload: `chips: []` and a zero summary.
- Empty output is `chips: []` with the `no hwmon sensors found` warning.
- Only context cancellation or deadline expiry is returned as an error.
- A nil runner returns an empty payload with the `runner is nil` warning.
- The output is deterministic: the same host output always produces the same
  payload.

## Discovery and compatibility

`Probe` reports `ONLINE` when `/sys/class/hwmon` exists, `UNAVAILABLE` with the
command error otherwise, and `OFFLINE` when no runner is available.
`Requirements` is empty because hwmon is kernel-provided. The plugin is
compatible with every OS family except `windows` and `router_switch`.

## Out of scope

- Any mutation: writing thresholds, changing fan curves, resetting alarms or
  hwmon settings.
- Richer attribute families: energy, humidity, intrusion, beep and PWM
  controls.
- Historical trending of sensor values (that belongs to the metrics store).
- Non-hwmon sensor sources such as IPMI, SMART or the GPU driver CLIs.

## Cross-host overview API

`GET /api/sensors` (`backend-go/pkg/sensorsapi`) aggregates the cached
`sensors` section of every host into one read-only fleet overview. It reads
only state already written by the 5-minute background sweep: it never probes a
host, opens SSH, runs a command or writes to the cache.

```json
{
  "success": true,
  "hosts": [
    {
      "host": "node-a",
      "summary": {"chips": 2, "sensors": 8, "temperatures": 5, "fans": 1, "voltages": 1, "powers": 1, "currents": 0, "critical": 0, "warning": 1, "maxTemperature": 72, "hottestSensor": "coretemp Package id 0", "truncated": false},
      "warnings": ["skipped 1 malformed hwmon readings"]
    }
  ],
  "totals": {"hosts": 1, "withAlerts": 1, "sensors": 8, "temperatures": 5, "fans": 1, "voltages": 1, "powers": 1, "currents": 0, "critical": 0, "warning": 1, "maxTemperature": 72, "hottestHost": "node-a", "hottestSensor": "coretemp Package id 0"},
  "warnings": []
}
```

- A host without a cached section (or with an empty payload) is skipped.
- A malformed or `null` cached entry becomes a row with the
  `malformed cached sensors entry` warning and a zero summary; it never fails
  the overview.
- Rows are sorted by display name, then host id. `totals` sums each row's
  `summary`, which is counted over every sensor before the plugin's 512-row cap,
  so it stays honest for truncated hosts. `withAlerts` counts hosts with
  `critical + warning > 0`.
- Fleet `maxTemperature` is the maximum over hosts that measured a temperature;
  `hottestHost` / `hottestSensor` identify that row (ties keep the first row).
- Only `GET` is allowed (`405` otherwise). A cache read error returns `500`
  with `{"success": false, "error": "..."}`.

## Sensors fleet view

The datacenter **Sensors** page (`src/components/SensorsView.tsx`, listed under
*System & Clock*) renders `GET /api/sensors`. It shows the fleet totals (hosts,
hosts with alerts, per-kind counts, critical/warning, the maximum temperature and
the hottest host and sensor), any top-level warnings, and one card per host with
its per-kind counts, critical/warning badges, maximum temperature, hottest
sensor, per-host warnings and a truncation marker when the plugin's 512-row cap
cut the cached list. The page is read-only: it only displays cached host
sections and never probes a host or changes anything.
