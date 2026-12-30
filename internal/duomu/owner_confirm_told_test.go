package duomu

import (
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// When the hub's own word on the results never reached the owner, the
// assistant's answer carries them instead, and says nothing twice.
func TestOwnerConfirmResultsGoWithTheAnswerWhenTheirSendFailed(t *testing.T) {
	const results = "按你的确认处理完了。\n\n发消息（elsewhere群）：已成功"
	for name, lose := range map[string]func(*directConfirm, *Trigger){
		"refused": nil,
		"never queued": func(d *directConfirm, got *Trigger) {
			if err := d.h.saveOwnerConfirms(got.ID, func(t *Trigger) { t.OwnerTold = "" }); err != nil {
				d.t.Fatal(err)
			}
		},
	} {
		for _, tc := range []struct{ label, answer, want string }{
			{"nothing left", ownerNothingLeft, results},
			{"repeats them", results + "\n\n表也收齐了", results + "\n\n表也收齐了"},
			{"more to say", "表收齐了，共 12 份\n「" + ownerNothingLeft + "」", results + "\n\n表收齐了，共 12 份"},
		} {
			answer, want := tc.answer, tc.want
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				d := newDirectConfirm(t)
				d.asks("/ai 整理一下，发给另一个群", sendElsewhere("一"))
				d.mu.Lock()
				d.replyFails = extproto.Errorf(extproto.ErrCannotSend, "飞书拒收")
				d.mu.Unlock()
				got := d.waitStatus(d.arrives("/ai 确认"), "queued")
				waitFor(t, "the send refused", func() bool {
					o := d.h.store.out(d.request(got.Ref).OwnerTold)
					return o != nil && o.State == extproto.DeliveryFailed
				})
				if lose != nil {
					lose(d, &got)
				}
				prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
				if !strings.Contains(prompt, "Duomu will send the results above to the owner.") {
					t.Fatalf("the assistant got\n%s", prompt)
				}
				if _, err := d.h.sendOut(got.Thread, answer, extproto.KindAnswer, runInfo{}, got.ID); err != nil {
					t.Fatal(err)
				}
				if reply := d.waitReply(); reply != want {
					t.Errorf("%q went out as %q, want %q", answer, reply, want)
				}
			})
		}
	}
}
