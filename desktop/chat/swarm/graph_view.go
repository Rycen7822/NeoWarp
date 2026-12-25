package swarm

import (
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderGraphTab(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(20),
	).Children(func() {
		ui.Text(t.T(i18n.KeyChatSwarmTabGraph)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
	_ = st
	_ = actions
}
