package installation

import (
	"testing"
	"time"
)

func TestBackupPlanIsChecked(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"0 * * * *": time.Hour, "0 1 * * *": 24 * time.Hour, "0 1 * * 0": 7 * 24 * time.Hour, "*/15 * * * *": 15 * time.Minute,
		"0 1,13 * * *": 12 * time.Hour, "0  2 * * 1-5": 72 * time.Hour, "0 2 1 * *": 31 * 24 * time.Hour, "0 0 * * 7": 7 * 24 * time.Hour,
		"0 9-17/4 * * *": 16 * time.Hour,
	} {
		plan, err := BackupPlan{Schedule: v, KeepDays: 14}.Check()
		if err != nil {
			t.Errorf("%s: %v", v, err)
			continue
		}
		if got, _ := ScheduleInterval(plan.Schedule); got != want {
			t.Errorf("%s: interval %v, want %v", v, got, want)
		}
	}
	for _, v := range []string{"", "none", "daily", "* * * *", "* * * * * root", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *",
		"* * * * 8", "5/2 * * * *", "*/0 * * * *", "5-1 * * * *", "* * * * mon", "@daily", "0 1 * * *\n* * * * * root x",
		"0 1 * * *\t", "%", "0 0 30 2 *", "0 0 29 2 *", "0 0 1 */2 *"} {
		if plan, err := (BackupPlan{Schedule: v, KeepDays: 14}).Check(); err == nil {
			t.Errorf("%q was taken as %q", v, plan.Schedule)
		}
	}
	for _, days := range []int{0, -1, 3651} {
		if _, err := (BackupPlan{Schedule: "0 1 * * *", KeepDays: days}).Check(); err == nil {
			t.Errorf("%d days were taken", days)
		}
	}
	if plan, err := DefaultBackupPlan.Check(); err != nil || plan != DefaultBackupPlan {
		t.Errorf("the default is %+v, %v", plan, err)
	}
}
