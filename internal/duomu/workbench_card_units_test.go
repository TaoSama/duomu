package duomu

import (
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A card shows a number and a unit it knows, and nothing that merely starts
// with a number.
func TestWorkbenchCardFigures(t *testing.T) {
	for _, value := range []string{
		"0", "-3", "+3.5", "1204", "1,204", "2,340 元", "8.32 kWh", "25.1 °C", "60%", "41 %", "1e+26 B", "1.2e-07 kWh",
		"3 / 5", "3 / 5 本", "3/5 本", "3 本", "5.5 小时", "1.2万次", "1.2 万", "428.5M tok", "300 /min", "12 次/分", "1.5 m³/h", "18.4 km", "12 A", "320 USD", "2 PRs",
	} {
		if m := (wbCardMetric{Label: "x", Value: value}); !m.settle() || m.Value != value {
			t.Errorf("%q is a reading, got %q", value, m.Value)
		}
	}
	for _, value := range []string{
		"", "open", "12 Elm Street", "12 Elm St", "12号", "12 号", "3号楼", "502室", "3 栋 502 室", "8 单元", "5 楼", "88弄", "221B", "12b", "12-3", "12/34", "12/30", "3/2 Elm",
		"12,34", "1.2.3", "12 #4", "10:30", "2026-12-30", "138 0013 8000", "12 kWh at home", "12 kWh/Elm", "12/", "5 kWh/h/d", "7 of Elm", "3 本 Elm", "home 12",
	} {
		if m := (wbCardMetric{Label: "x", Value: value}); m.settle() {
			t.Errorf("%q is no reading, kept as %q", value, m.Value)
		}
	}
	view := extproto.WorkbenchView{Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{
		{Kind: "metric", Label: "Home", Value: "12 Elm Street"}, {Kind: "metric", Label: "Gate", Value: "221B"}, {Kind: "metric", Label: "Power", Value: "8.32 kWh"}}}}}
	if got := cardFigures(wbViewCard(view)); got != "Power=8.32 kWh" {
		t.Errorf("a view's card holds %q", got)
	}
}
