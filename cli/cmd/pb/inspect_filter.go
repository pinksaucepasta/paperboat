package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The language of the console's search field (console/lib/inspector/search.ts), held to it by
// testdata/inspector_shared.json: filters that must all match, and the rest as one piece of text.
var (
	captureFilterPart = regexp.MustCompile(`(?i)(^|\s)(status|method|path|header|after|before):((?:[^\s"]|"[^"]*")+)`)
	filterStatusClass = regexp.MustCompile(`(?i)^[1-5]xx$`)
	filterStatus      = regexp.MustCompile(`^\d{3}$`)
	filterAge         = regexp.MustCompile(`(?i)^(\d{1,6})([smhd])$`)
)

type captureTest func(inspectorCapture) bool

// captureFilter reads a filter. wrong names the filters whose value makes no sense; they are looked for as text.
func captureFilter(text string, now time.Time) (matches captureTest, wrong []string) {
	var tests []captureTest
	var after, before []filterMoment
	words, end := "", 0
	for _, at := range captureFilterPart.FindAllStringSubmatchIndex(text, -1) {
		key, value := strings.ToLower(text[at[4]:at[5]]), strings.ReplaceAll(text[at[6]:at[7]], `"`, "")
		if key == "after" || key == "before" {
			moment, ok := parseFilterMoment(value, now)
			if !ok {
				wrong = append(wrong, key+":"+value)
				continue
			}
			if key == "after" {
				after = append(after, moment)
			} else {
				before = append(before, moment)
			}
		} else if test := captureFilterTest(key, value); test != nil {
			tests = append(tests, test)
		} else {
			wrong = append(wrong, key+":"+value)
			continue
		}
		words, end = words+text[end:at[0]], at[1]
	}
	words = strings.TrimSpace(words + text[end:])
	// A time of day is the last one that passed, and the end of a range comes after its start (23:50 to 00:10).
	var from time.Time
	yesterday := false
	for _, moment := range after {
		shifted := moment.clock && moment.at.After(now)
		if shifted {
			moment.at = moment.at.AddDate(0, 0, -1)
		}
		if moment.at.After(from) {
			from, yesterday = moment.at, shifted
		}
	}
	for _, moment := range before {
		until := moment.at
		if moment.clock && yesterday {
			until = until.AddDate(0, 0, -1)
		}
		if moment.clock && !until.After(from) {
			until = until.AddDate(0, 0, 1)
		}
		tests = append(tests, func(record inspectorCapture) bool { return record.StartedAt.Before(until) })
	}
	tests = append(tests, func(record inspectorCapture) bool { return !record.StartedAt.Before(from) })
	if words != "" {
		tests = append(tests, captureHasText(words))
	}
	return func(record inspectorCapture) bool {
		for _, test := range tests {
			if !test(record) {
				return false
			}
		}
		return true
	}, wrong
}

func captureFilterTest(key, value string) captureTest {
	switch key {
	case "status":
		switch {
		case strings.EqualFold(value, "none"):
			return func(record inspectorCapture) bool { return record.ResponseStatus == 0 && visitorStatus(record) > 0 }
		case filterStatusClass.MatchString(value):
			return func(record inspectorCapture) bool { return visitorStatus(record)/100 == int(value[0]-'0') }
		case filterStatus.MatchString(value):
			return func(record inspectorCapture) bool { return strconv.Itoa(visitorStatus(record)) == value }
		}
		return nil
	case "method":
		return func(record inspectorCapture) bool { return strings.EqualFold(record.Method, value) }
	case "path":
		return func(record inspectorCapture) bool { return hasFold(capturePath(record.URL), value) }
	}
	name, wanted, _ := strings.Cut(value, "=")
	if name == "" {
		return nil
	}
	return func(record inspectorCapture) bool {
		return captureHasHeader(record, func(each, text string) bool {
			return strings.EqualFold(each, name) && hasFold(text, wanted)
		})
	}
}

func hasFold(text, part string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(part))
}

func captureHasHeader(record inspectorCapture, test func(name, value string) bool) bool {
	for _, headers := range []map[string][]string{record.RequestHeaders, record.ResponseHeaders} {
		for name, values := range headers {
			for _, value := range values {
				if test(name, value) {
					return true
				}
			}
		}
	}
	return false
}

func captureHasText(words string) captureTest {
	return func(record inspectorCapture) bool {
		status := ""
		if record.ResponseStatus != 0 {
			status = strconv.Itoa(record.ResponseStatus)
		}
		return hasFold(fmt.Sprintf("%s %s %s", record.Method, record.URL, status), words) ||
			captureHasHeader(record, func(name, value string) bool { return hasFold(name+": "+value, words) }) ||
			record.RequestBodyEnc != "base64" && hasFold(record.RequestBody, words) ||
			record.ResponseBodyEnc != "base64" && hasFold(record.ResponseBody, words)
	}
}

// visitorStatus is what the visitor got: 502 when the service did not answer, 0 for a private connection.
func visitorStatus(record inspectorCapture) int {
	if record.ResponseStatus == 0 && record.ErrorCode != "opaque_native_connection" {
		return 502
	}
	return record.ResponseStatus
}

// capturePath is the path and query of a captured URL.
func capturePath(raw string) string {
	if _, rest, found := strings.Cut(raw, "://"); found {
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			return rest[slash:]
		}
		return "/"
	}
	return raw
}

type filterMoment struct {
	at    time.Time
	clock bool
}

// parseFilterMoment reads 15m (ago), 10:30 (of today) or a date with an optional time, in the zone of now.
func parseFilterMoment(value string, now time.Time) (filterMoment, bool) {
	if age := filterAge.FindStringSubmatch(value); age != nil {
		count, _ := strconv.Atoi(age[1])
		unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[strings.ToLower(age[2])]
		return filterMoment{at: now.Add(-time.Duration(count) * unit)}, true
	}
	for _, layout := range []string{"15:04", "15:04:05"} {
		if clock, err := time.Parse(layout, value); err == nil {
			year, month, day := now.Date()
			return filterMoment{at: time.Date(year, month, day, clock.Hour(), clock.Minute(), clock.Second(), 0, now.Location()), clock: true}, true
		}
	}
	for _, layout := range []string{time.DateOnly, "2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02T15:04Z07:00", time.RFC3339} {
		if at, err := time.ParseInLocation(layout, strings.ToUpper(value), now.Location()); err == nil {
			return filterMoment{at: at}, true
		}
	}
	return filterMoment{}, false
}
