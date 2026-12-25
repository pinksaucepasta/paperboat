package database

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

const infoJSON = `[{"name":"paperboat","status":{"code":0,"message":"ok"},"repo":[{"key":1,"status":{"code":0,"message":"ok"}}],"backup":[
 {"label":"20261220-010003F","type":"full","error":false,"timestamp":{"start":1000,"stop":1100},"annotation":{"users":"3","computers":"5","release":"1.2.3","arch":"ARCH"}},
 {"label":"20261221-010003F_20261222-010003D","type":"diff","error":false,"timestamp":{"start":3000,"stop":3100}},
 {"label":"20261221-010003F_20261223-010003D","type":"diff","error":true,"timestamp":{"start":5000,"stop":5100}}]}]`

func TestPointsAreTheGoodBackupsNewestFirst(t *testing.T) {
	list, err := parsePoints([]byte(strings.ReplaceAll(infoJSON, "ARCH", runtime.GOARCH)))
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	if list[0].Time.Unix() != 3100 || list[0].People != -1 || list[1].People != 3 || list[1].Computers != 5 || list[1].Release != "1.2.3" {
		t.Errorf("%+v", list)
	}
	for at, ok := range map[int64]bool{1099: false, 1100: true, 9999: true} {
		if err := checkPoint(list, time.Unix(at, 0)); (err == nil) != ok {
			t.Errorf("a restore to %d: %v", at, err)
		}
	}
	if err := checkPoint(list, time.Time{}); err != nil {
		t.Error(err)
	}
}

func TestABackupOfAnotherProcessorIsRefused(t *testing.T) {
	list, err := parsePoints([]byte(strings.ReplaceAll(infoJSON, "ARCH", "s390x")))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPoint(list, time.Unix(2000, 0)); err == nil || !strings.Contains(err.Error(), "s390x") {
		t.Errorf("%v", err)
	}
}

func TestAnUnreadableListIsNotCalledEmpty(t *testing.T) {
	stanza := func(code, message string) string {
		return `[{"status":{"code":99,"message":"other"},"backup":[],"repo":[{"key":1,"status":{"code":` + code + `,"message":"` + message + `"}}]}]`
	}
	for name, c := range map[string]struct {
		info string
		want error
	}{
		"nothing at all":          {`[]`, ErrNoBackups},
		"no stanza":               {stanza("1", "missing stanza path"), ErrNoBackups},
		"no backup":               {stanza("2", "no valid backups"), ErrNoBackups},
		"wrong key":               {stanza("99", "[CryptoError] unable to flush"), ErrWrongKey},
		"wrong key, read as text": {stanza("99", "[FormatError] key/value found outside of section at line 1: \x1f\xfe\x02"), ErrWrongKey},
	} {
		if _, err := parsePoints([]byte(c.info)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parsePoints([]byte(stanza("99", "connection refused"))); err == nil || errors.Is(err, ErrNoBackups) {
		t.Errorf("a place that is away: %v", err)
	}
}
