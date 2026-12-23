//go:build !windows

package sys

// macOS 热键跟随菜单栏主循环退出。
func ListenKnobKeys(on func(KnobKey), onErr func(error)) (func(), error) {
	return func() {}, StartKnobKeys(on, onErr)
}
