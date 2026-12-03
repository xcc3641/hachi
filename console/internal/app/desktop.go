package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/buildinfo"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/notify"
	"github.com/xcc3641/hachi/console/internal/pages/settings"
	"github.com/xcc3641/hachi/console/internal/style"
)

// keychain is mygo.Secrets as conn.Secrets: the login Keychain, service
// "Hachi Console" ("Hachi Console (dev)" under mygo dev, whose builds are
// signed differently and would make macOS ask on every read of the app's
// entries), account = conn.TokenKey(server). Both are words a person
// recognizes in Keychain Access.
type keychain struct{}

func (keychain) store() mygo.SecretsModule {
	if mygo.IsDev() {
		return mygo.Secrets.Service(KeychainService + " (dev)")
	}
	return mygo.Secrets.Service(KeychainService)
}

// KeychainService is the service of the app's keychain entries.
const KeychainService = "Hachi Console"

func (k keychain) Get(key string) ([]byte, error) {
	b, err := k.store().Get(key)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return nil, conn.ErrNoSecret
	}
	return b, err
}
func (k keychain) Set(key string, v []byte) error { return k.store().Set(key, v) }
func (k keychain) Delete(key string) error        { return k.store().Delete(key) }

// Run is the desktop app: one main window that remembers its frame,
// the menu bar, hachi:// deep links, the keychain and config.json. It
// returns when the app quits.
func Run(pages nav.Registry, home string) error {
	// HACHI_CONSOLE_SELFTEST=1 is the startup self-check (scripts/package-console.sh): the
	// real startup path with the real config and keychain, a window shown
	// without taking focus, and then exit 0 as soon as the first frame has
	// been drawn and the event loop runs a posted function. If that does not
	// happen within selfTestTimeout it dumps every goroutine and exits 3:
	// that is the "window never appears, not responding" failure.
	selftest := os.Getenv("HACHI_CONSOLE_SELFTEST") != ""
	var frames atomic.Int64
	if selftest {
		go func() {
			time.Sleep(selfTestTimeout)
			fmt.Fprintf(os.Stderr, "selftest: FAILED: no frame or no event loop within %s (frames=%d)\n", selfTestTimeout, frames.Load())
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
			os.Exit(3)
		}()
	}
	if !selftest && !mygo.App.RequestSingleInstanceLock() {
		return nil // the running one takes over (Windows / Linux; macOS routes URLs itself)
	}
	cfgPath, notifyPath := "config.json", "notify.json"
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil {
		cfgPath, notifyPath = filepath.Join(dir, "config.json"), filepath.Join(dir, "notify.json")
	}
	a := New(Options{
		Pages:   pages,
		Home:    home,
		Secrets: keychain{},
		Config:  FileConfig{Path: cfgPath},
		Dev:     os.Getenv("HACHI_CONSOLE_DEV") != "",
	})
	var win *mygo.Window
	menu := a.menu()
	applyThemeSource := func(m style.ThemeMode) {
		switch m {
		case style.ThemeDark:
			mygo.Theme.SetSource(mygo.ThemeDark)
		case style.ThemeSystem:
			mygo.Theme.SetSource(mygo.ThemeSystem)
		default:
			mygo.Theme.SetSource(mygo.ThemeLight)
		}
	}
	a.SystemDark = mygo.Theme.IsDark
	a.OnThemeChange = applyThemeSource
	applyThemeSource(a.ThemeMode())
	settings.GetThemeMode = a.ThemeMode
	settings.SetThemeMode = a.SetThemeMode
	a.OnStateChange = func(s conn.State) {
		if it := menu.ItemByID("disconnect"); it != nil {
			it.SetEnabled(s.Paired())
		}
	}
	redraw := func() {
		if win != nil {
			win.Invalidate()
		}
	}
	// Registered before Run, so the URL a cold start brings comes too.
	mygo.App.OnOpenURL(func(raw string) {
		a.OpenURL(raw)
		if win != nil {
			win.Show()
			win.Focus()
		}
		redraw()
	})
	mygo.App.OnSecondInstance(func(args []string, _ string) {
		for _, arg := range args {
			if strings.HasPrefix(strings.ToLower(arg), "hachi:") {
				a.OpenURL(arg)
			}
		}
		if win != nil {
			win.Restore()
			win.Focus()
		}
		redraw()
	})
	// System notifications (M4-7), from every paired server: an ID is the
	// issue's deep link with ?server=, so a click switches to that server
	// and opens it, one of an earlier run too (registered before Run).
	notifier := notify.New(notify.Options{
		Store:   notify.FileStore{Path: notifyPath},
		Sender:  notify.System{},
		Sources: a.NotifySources,
	})
	settings.Notifier = notifier
	mygo.App.OnNotificationClick(func(id string) {
		if strings.HasPrefix(id, "hachi:") {
			a.OpenURL(id)
		}
		if win != nil {
			win.Show()
			win.Focus()
		}
		redraw()
	})
	mygo.App.OnDidBecomeActive(func() { mygo.ClearNotifications() })
	for _, arg := range os.Args[1:] { // Windows / Linux pass the URL as an argument
		if strings.HasPrefix(strings.ToLower(arg), "hachi:") {
			a.OpenURL(arg)
		}
	}
	mygo.App.SetMenu(menu)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	mygo.App.WhenReady(func() {
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "Hachi",
			Width:     1280,
			Height:    820,
			MinWidth:  1040,
			MinHeight: 640,
			StateKey:  "main",
			Hidden:    selftest,
			Content: ui.View(func(c *ui.Context) {
				frames.Add(1)
				a.View(c)
			}),
		})
		if selftest {
			win.ShowInactive() // frames are drawn, focus stays where it is
		}
		a.SetPost(func(fn func()) { win.Update(fn) })
		a.Start(ctx)
		if selftest {
			go func() {
				for frames.Load() == 0 {
					time.Sleep(20 * time.Millisecond)
				}
				win.Update(func() { // only runs if the event loop is alive
					fmt.Printf("selftest: ok (frames=%d, version=%s, state=%s)\n", frames.Load(), buildinfo.Current().Summary(), a.SelfTestState())
					mygo.App.Exit(0)
				})
			}()
			return
		}
		go notifier.Run(ctx)
	})
	return mygo.App.Run()
}

// selfTestTimeout is how long the startup self-check waits for the first
// frame and a turn of the event loop.
const selfTestTimeout = 15 * time.Second

// menu is the menu bar: 视图 (refresh), 前往 (each sidebar
// page, ⌘1…), 连接 (disconnect), with the system's app, edit and window
// menus. Clicks run on the main thread, as the view does.
func (a *App) menu() *mygo.Menu {
	click := func(fn func()) func(*mygo.MenuItem, *mygo.Window) {
		return func(_ *mygo.MenuItem, w *mygo.Window) {
			fn()
			if w != nil {
				w.Invalidate()
			}
			for _, win := range mygo.Windows() {
				win.Invalidate()
			}
		}
	}
	var items []*mygo.MenuItem
	if runtime.GOOS == "darwin" {
		items = append(items, &mygo.MenuItem{Role: mygo.RoleAppMenu})
	}
	goItems := []*mygo.MenuItem{
		{Label: "快速跳转…", Accelerator: "CmdOrCtrl+K", Click: click(a.TogglePalette)},
		mygo.Separator(),
	}
	scMap := map[string]string{}
	for i, p := range ShortcutPages(a.pages, a.opts.Dev) {
		scMap[p.ID] = fmt.Sprintf("CmdOrCtrl+%d", i+1)
	}
	for _, g := range nav.Groups {
		for i := range a.pages {
			p := &a.pages[i]
			if p.Group != g || (g == nav.GroupDev && !a.opts.Dev) {
				continue
			}
			path := p.Pattern()
			it := &mygo.MenuItem{Label: p.Title, Click: click(func() { a.Go(path) })}
			if acc, ok := scMap[p.ID]; ok {
				it.Accelerator = acc
			}
			if p.ID == "settings" {
				it.Accelerator = "CmdOrCtrl+,"
			}
			goItems = append(goItems, it)
		}
	}
	goItems = append(goItems, mygo.Separator(),
		&mygo.MenuItem{Label: "后退", Accelerator: "CmdOrCtrl+[", Click: click(func() { a.Router().Back() })},
		&mygo.MenuItem{Label: "前进", Accelerator: "CmdOrCtrl+]", Click: click(func() { a.Router().Forward() })},
	)
	items = append(items,
		&mygo.MenuItem{Role: mygo.RoleEditMenu},
		&mygo.MenuItem{Label: "视图", Submenu: []*mygo.MenuItem{
			{Label: "刷新", Accelerator: "CmdOrCtrl+R", Click: click(a.Refresh)},
			mygo.Separator(),
			{Label: "切换浅色 / 深色模式", Accelerator: "CmdOrCtrl+Shift+D", Click: click(a.ToggleDark)},
			{Label: "外观：浅色", Click: click(func() { a.SetThemeMode(style.ThemeLight) })},
			{Label: "外观：深色", Click: click(func() { a.SetThemeMode(style.ThemeDark) })},
			{Label: "外观：跟随系统", Click: click(func() { a.SetThemeMode(style.ThemeSystem) })},
			mygo.Separator(),
			{Role: mygo.RoleToggleFullScreen},
		}},
		&mygo.MenuItem{Label: "前往", Submenu: goItems},
		&mygo.MenuItem{Label: "连接", Submenu: []*mygo.MenuItem{
			{ID: "disconnect", Label: "断开连接", Disabled: true, Click: click(a.Disconnect)},
		}},
		&mygo.MenuItem{Role: mygo.RoleWindowMenu},
	)
	return mygo.NewMenu(items)
}

// SelfTestState is one line for the startup self-check: the current server
// and its connection state.
func (a *App) SelfTestState() string {
	st := a.Conn().Status()
	return fmt.Sprintf("%s %s", st.Server, st.State)
}
