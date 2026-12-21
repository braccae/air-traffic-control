package sensors

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	// maxSensors bounds the visible list on hosts with many chips. The
	// summary still counts every sensor, so truncation never hides the
	// hottest temperature or the per-kind totals.
	maxSensors = 512

	kindTemperature = "temperature"
	kindFan         = "fan"
	kindVoltage     = "voltage"
	kindPower       = "power"
	kindCurrent     = "current"

	statusCritical = "critical"
	statusWarning  = "warning"
	statusOK       = "ok"
)

// sensorKindDef maps one hwmon file prefix to its payload kind, unit and the
// divisor that turns the raw sysfs value into that unit.
type sensorKindDef struct {
	prefix  string
	kind    string
	unit    string
	divisor float64
}

// sensorKindDefs is ordered; "in" must stay after the longer prefixes so a
// file such as "power1_input" is not mistaken for a voltage.
var sensorKindDefs = []sensorKindDef{
	{prefix: "temp", kind: kindTemperature, unit: "°C", divisor: 1000}, // millidegrees
	{prefix: "fan", kind: kindFan, unit: "RPM", divisor: 1},            // revolutions per minute
	{prefix: "in", kind: kindVoltage, unit: "V", divisor: 1000},        // millivolts
	{prefix: "power", kind: kindPower, unit: "W", divisor: 1e6},        // microwatts
	{prefix: "curr", kind: kindCurrent, unit: "A", divisor: 1000},      // milliamps
}

// knownSensorAttributes are the attributes the plugin consumes. Anything else
// a chip exposes (for example crit_alarm, emergency or average) is ignored
// silently: it is not invented into a reading.
var knownSensorAttributes = map[string]bool{
	"input": true,
	"label": true,
	"max":   true,
	"crit":  true,
	"min":   true,
	"alarm": true,
}

// sensorAttrs collects one sensor's raw attribute files.
type sensorAttrs struct {
	def   sensorKindDef
	attrs map[string]string
}

// chipData collects one hwmon device directory.
type chipData struct {
	name    string
	path    string
	sensors map[string]*sensorAttrs
}

// sensorRow is one parsed sensor with the chip it belongs to, used for the
// global sort before the payload is grouped back into chips.
type sensorRow struct {
	chipName string
	chipPath string
	sensor   Sensor
}

// parseHwmon parses `<path>\t<value>` pairs printed by readCommand into chips,
// a summary counted over every sensor before the cap, and warnings.
//
// Rules:
//   - a line without a tab, or with an empty path, is malformed;
//   - "name" names its chip directory; a chip without one is named after the
//     directory (hwmonN);
//   - <kind><n>_input is a sensor, and label/max/crit/min/alarm attach to it;
//   - an unknown attribute, or a sensor key with no input, is ignored;
//   - a non-numeric input drops that sensor; a non-numeric numeric attribute is
//     ignored. Both are counted in ONE malformed warning;
//   - rows are sorted by status rank, kind, value descending, chip, label and
//     path, then capped at maxSensors.
func parseHwmon(out string) ([]Chip, Summary, []string) {
	chipsByPath := make(map[string]*chipData)
	malformed := 0

	for _, raw := range strings.Split(out, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		path, value, ok := strings.Cut(raw, "\t")
		if !ok {
			malformed++
			continue
		}
		path = strings.TrimSpace(path)
		if path == "" {
			malformed++
			continue
		}
		value = strings.TrimSpace(value)

		dir := filepath.Dir(path)
		chip := chipsByPath[dir]
		if chip == nil {
			chip = &chipData{path: dir, sensors: make(map[string]*sensorAttrs)}
			chipsByPath[dir] = chip
		}

		base := filepath.Base(path)
		if base == "name" {
			chip.name = value
			continue
		}
		def, key, attr, ok := parseSensorFile(base)
		if !ok {
			continue
		}
		entry := chip.sensors[key]
		if entry == nil {
			entry = &sensorAttrs{def: def, attrs: make(map[string]string)}
			chip.sensors[key] = entry
		}
		entry.attrs[attr] = value
	}

	// Walk chip directories in sorted order so even rows that compare equal
	// (or carry a NaN value) land in the payload deterministically.
	chipPaths := make([]string, 0, len(chipsByPath))
	for path := range chipsByPath {
		chipPaths = append(chipPaths, path)
	}
	sort.Strings(chipPaths)

	rows := make([]sensorRow, 0)
	for _, path := range chipPaths {
		chip := chipsByPath[path]
		name := chip.name
		if name == "" {
			name = filepath.Base(chip.path)
		}
		keys := make([]string, 0, len(chip.sensors))
		for key := range chip.sensors {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			entry := chip.sensors[key]
			raw, ok := entry.attrs["input"]
			if !ok {
				continue
			}
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				malformed++
				continue
			}
			sensor := Sensor{
				Kind:  entry.def.kind,
				Value: value / entry.def.divisor,
				Unit:  entry.def.unit,
				Path:  filepath.Join(chip.path, key+"_input"),
			}
			if label, ok := entry.attrs["label"]; ok {
				sensor.Label = label
			}
			sensor.Max = scaledAttribute(entry.attrs, "max", entry.def.divisor, &malformed)
			sensor.Crit = scaledAttribute(entry.attrs, "crit", entry.def.divisor, &malformed)
			sensor.Min = scaledAttribute(entry.attrs, "min", entry.def.divisor, &malformed)
			sensor.Alarm = alarmAttribute(entry.attrs, &malformed)
			sensor.Status = sensorStatus(sensor)
			rows = append(rows, sensorRow{chipName: name, chipPath: chip.path, sensor: sensor})
		}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if ra, rb := statusRank(a.sensor.Status), statusRank(b.sensor.Status); ra != rb {
			return ra < rb
		}
		if a.sensor.Kind != b.sensor.Kind {
			return a.sensor.Kind < b.sensor.Kind
		}
		if a.sensor.Value != b.sensor.Value {
			return a.sensor.Value > b.sensor.Value
		}
		if a.chipName != b.chipName {
			return a.chipName < b.chipName
		}
		if a.sensor.Label != b.sensor.Label {
			return a.sensor.Label < b.sensor.Label
		}
		return a.sensor.Path < b.sensor.Path
	})

	// Summarize before capping: the summary describes the host, not the
	// visible page.
	summary := Summary{}
	chipsSeen := make(map[string]bool)
	haveTemperature := false
	for _, row := range rows {
		s := row.sensor
		summary.Sensors++
		chipsSeen[row.chipPath] = true
		switch strings.ToLower(strings.TrimSpace(s.Status)) {
		case statusCritical:
			summary.Critical++
		case statusWarning:
			summary.Warning++
		}
		switch s.Kind {
		case kindTemperature:
			summary.Temperatures++
			if !haveTemperature || s.Value > summary.MaxTemperature {
				haveTemperature = true
				summary.MaxTemperature = s.Value
				if s.Label != "" {
					summary.HottestSensor = row.chipName + " " + s.Label
				} else {
					summary.HottestSensor = s.Path
				}
			}
		case kindFan:
			summary.Fans++
		case kindVoltage:
			summary.Voltages++
		case kindPower:
			summary.Powers++
		case kindCurrent:
			summary.Currents++
		}
	}
	summary.Chips = len(chipsSeen)

	warnings := make([]string, 0)
	if malformed > 0 {
		warnings = append(warnings, fmt.Sprintf("skipped %d malformed hwmon readings", malformed))
	}
	if len(rows) > maxSensors {
		dropped := len(rows) - maxSensors
		rows = rows[:maxSensors]
		summary.Truncated = true
		warnings = append(warnings, fmt.Sprintf("sensor list truncated to %d entries: %d dropped", maxSensors, dropped))
	}
	if len(rows) == 0 {
		warnings = append(warnings, "no hwmon sensors found")
	}

	// Group the kept rows back into chips, preserving the sorted order:
	// flattening the payload yields exactly the capped row list.
	chips := make([]Chip, 0)
	index := make(map[string]int)
	for _, row := range rows {
		if i, ok := index[row.chipPath]; ok {
			chips[i].Sensors = append(chips[i].Sensors, row.sensor)
			continue
		}
		index[row.chipPath] = len(chips)
		chips = append(chips, Chip{Name: row.chipName, Path: row.chipPath, Sensors: []Sensor{row.sensor}})
	}
	return chips, summary, warnings
}

// parseSensorFile splits an hwmon attribute file name into its kind, sensor
// key ("temp1") and attribute ("input"). ok is false for anything that is not
// a known sensor attribute.
func parseSensorFile(base string) (sensorKindDef, string, string, bool) {
	for _, def := range sensorKindDefs {
		rest, found := strings.CutPrefix(base, def.prefix)
		if !found {
			continue
		}
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits == 0 || digits >= len(rest) || rest[digits] != '_' {
			continue
		}
		attr := rest[digits+1:]
		if !knownSensorAttributes[attr] {
			return sensorKindDef{}, "", "", false
		}
		return def, def.prefix + rest[:digits], attr, true
	}
	return sensorKindDef{}, "", "", false
}

// scaledAttribute parses and scales an optional threshold. A missing value is
// zero; an unparseable one is skipped and counted.
func scaledAttribute(attrs map[string]string, name string, divisor float64, malformed *int) float64 {
	raw, ok := attrs[name]
	if !ok {
		return 0
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		*malformed = *malformed + 1
		return 0
	}
	return value / divisor
}

// alarmAttribute reports whether the chip raised <kind><n>_alarm.
func alarmAttribute(attrs map[string]string, malformed *int) bool {
	raw, ok := attrs["alarm"]
	if !ok {
		return false
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		*malformed = *malformed + 1
		return false
	}
	return value != 0
}

// sensorStatus derives the status from the thresholds:
//   - temperature: critical on an alarm or at/above crit, warning at/above
//     max, otherwise ok;
//   - fan, voltage, power and current: warning on an alarm, otherwise ok.
func sensorStatus(s Sensor) string {
	if s.Kind == kindTemperature {
		if s.Alarm || (s.Crit > 0 && s.Value >= s.Crit) {
			return statusCritical
		}
		if s.Max > 0 && s.Value >= s.Max {
			return statusWarning
		}
		return statusOK
	}
	if s.Alarm {
		return statusWarning
	}
	return statusOK
}

// statusRank orders the most urgent status first.
func statusRank(status string) int {
	switch status {
	case statusCritical:
		return 0
	case statusWarning:
		return 1
	default:
		return 2
	}
}
