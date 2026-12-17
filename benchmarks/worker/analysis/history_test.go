package analysis

import "testing"

func TestCheckHistory(t *testing.T) {
	history := groups("old", 100, 100, 100, 100, 100, 100, 100, 100, 100)
	for _, test := range []struct {
		name      string
		candidate []Group
		history   []Group
		want      string
	}{
		{"drop", groups("new", 60, 60, 60), history, "regression"},
		{"stable", groups("new", 100, 100, 100), history, "no_change_detected"},
		{"rise", groups("new", 150, 150, 150), history, "change_detected"},
		{"short history", groups("new", 60, 60, 60), history[:2], "insufficient_data"},
	} {
		t.Run(test.name, func(t *testing.T) {
			report, err := Compare(history[:3], test.candidate, 10)
			if err != nil {
				t.Fatal(err)
			}
			if err := CheckHistory(&report, test.history); err != nil {
				t.Fatal(err)
			}
			if report.EDPELT.Verdict != test.want {
				t.Fatalf("result=%+v", report.EDPELT)
			}
			if test.name == "drop" && (report.Verdict != "regression" || len(report.EDPELT.Changes) != 1 || report.EDPELT.Changes[0] != 9) {
				t.Fatalf("report=%+v EDPELT=%+v", report, report.EDPELT)
			}
		})
	}
}

func TestHistoryRegressionOverridesBaseline(t *testing.T) {
	baseline := groups("base", 100, 100, 100)
	candidate := groups("candidate", 100, 100, 100)
	report, err := Compare(baseline, candidate, 10)
	if err != nil {
		t.Fatal(err)
	}
	history := groups("previous", 150, 150, 150, 150, 150, 150, 150, 150, 150)
	if err := CheckHistory(&report, history); err != nil {
		t.Fatal(err)
	}
	if report.Verdict != "regression" || report.EDPELT.Verdict != "regression" {
		t.Fatalf("report=%+v evidence=%+v", report, report.EDPELT)
	}

}

func TestHistoryThresholdBoundary(t *testing.T) {
	history := groups("old", 100, 100, 100, 100, 100, 100, 100, 100, 100)
	report, err := Compare(history[:3], groups("new", 70, 70, 70), 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHistory(&report, history); err != nil {
		t.Fatal(err)
	}
	if report.Verdict != "no_regression" || report.EDPELT.ChangePercent != -30 {
		t.Fatalf("report=%+v evidence=%+v", report, report.EDPELT)
	}
}
