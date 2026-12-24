// Package desktop is Pintu's desktop shell (Wails): a tray icon with a
// small attached panel for approving requests, and the main window for
// setup, the dashboard and settings. Both windows load Pintu's own page
// (package localui) through the Wails asset server, so the page has no
// network listener at all.
package desktop

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

// AppID is Pintu's name to the system: the bundle on macOS, and on Linux the
// .desktop file, which is how desktops find the name and icon for its windows
// and notifications.
const AppID = "computer.pintu.app"

// Options configure the shell.
type Options struct {
	Handler  http.Handler           // serves "/" (main window), "/panel" and "/api/…"
	AppIcon  []byte                 // PNG
	TrayIcon func(open bool) []byte // PNG, closed or open door; a black template image on macOS
	PillDoor []byte                 // PNG, the open door in white, for the amber pill (macOS)
	Logger   *slog.Logger
	// ShowMain opens the main window at start (first run).
	ShowMain bool
	// ConfirmQuit is asked before quitting; it returns the question to ask
	// (e.g. when sessions are active), or "" to quit right away.
	ConfirmQuit func() (title, message, ok string)
	// OnQuit runs when the user quits (after any confirmation).
	OnQuit func()
	// OnLock locks an unlock (from a notification's Lock now).
	OnLock func(sessionID string)
	// InstanceID keeps one Pintu per data folder.
	InstanceID string
	// AutostartID registers "open at login"; empty disables it (development
	// and test instances must never add themselves to the login items).
	AutostartID string
	// Quiet never activates the app or focuses its windows, and runs
	// BeforeShow (on the main thread) before anything is shown. Tests use it
	// to keep the app out of the way of whoever is using the computer.
	Quiet      bool
	BeforeShow func()
}

// App is the running shell.
type App struct {
	opts  Options
	app   *application.App
	tray  *application.SystemTray
	main  *application.WebviewWindow
	panel *application.WebviewWindow

	mu            sync.Mutex
	pending       int
	unlocked      bool         // the menu-bar door is open
	mainOpen      atomic.Bool  // the window is open (however covered)
	pill          Pill         // what the amber pill shows, while unlocked
	notes         *notes       // native notifications (macOS app bundle only)
	held          atomic.Int32 // Touch ID prompts in flight (the panel stays up)
	quitting      bool
	fakeAutostart bool // when AutostartID is empty
}

// requestNote is the notification that Claude is waiting (Linux).
const requestNote = "request"

const (
	panelWidth  = 360
	panelHeight = 420
)

// New prepares the shell. Call Run on the main goroutine.
func New(opts Options) *App {
	d := &App{opts: opts}
	// Native notifications need an app bundle (a bundle identifier); a bare
	// binary (development, tests) goes without.
	var services []application.Service
	d.notes, services = newNotes(d)
	// (Without a session bus the lock on the data folder still keeps a second
	// Pintu from starting; opening Pintu again just doesn't show its window.)
	var single *application.SingleInstanceOptions
	if haveSessionBus() {
		single = &application.SingleInstanceOptions{
			UniqueID: opts.InstanceID,
			// Opening Pintu again brings its window forward.
			OnSecondInstanceLaunch: func(s application.SecondInstanceData) { d.showMain("", s.AdditionalData["token"]) },
		}
	}
	allowWindow(opts.Logger)
	d.app = application.New(application.Options{
		Name:        "Pintu",
		Description: "Let Claude use this computer, only when you unlock it.",
		Services:    services,
		// Quit from the Dock (or the system): ask first, as Quit in the menu
		// does, while an app is unlocked. The question can't be asked here
		// (this runs on the main thread), so this attempt is cancelled and
		// Quit asks, then quits for real.
		ShouldQuit: func() bool {
			if d.isQuitting() || d.opts.ConfirmQuit == nil {
				return true
			}
			if title, _, _ := d.opts.ConfirmQuit(); title == "" {
				return true
			}
			d.Quit()
			return false
		},
		Icon:   opts.AppIcon,
		Logger: opts.Logger,
		Assets: application.AssetOptions{Handler: opts.Handler},
		Mac: application.MacOptions{
			// A tray app: no Dock icon, and closing the window doesn't quit.
			ActivationPolicy: application.ActivationPolicyAccessory,
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Windows:        application.WindowsOptions{DisableQuitOnLastWindowClosed: true},
		Linux:          application.LinuxOptions{DisableQuitOnLastWindowClosed: true, ApplicationID: AppID},
		SingleInstance: single,
		OnShutdown: func() {
			if opts.OnQuit != nil {
				opts.OnQuit()
			}
		},
	})

	d.main = d.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      "main",
		Title:     "Pintu",
		Width:     900,
		Height:    620,
		MinWidth:  760,
		MinHeight: 520,
		URL:       "/",
		Hidden:    true, // shown once the app has started (see ShowMain)
		Mac: application.MacWindow{
			// The page draws its own title bar (CSS --wails-draggable), so
			// buttons in it stay clickable.
			TitleBar: application.MacTitleBarHiddenInsetUnified,
			Backdrop: application.MacBackdropNormal,
		},
		BackgroundColour: background(),
		KeyBindings: map[string]func(application.Window){
			"CmdOrCtrl+W": func(application.Window) { d.hideMain() },
			"CmdOrCtrl+,": func(application.Window) { d.ShowMain("settings") },
			"CmdOrCtrl+Q": func(application.Window) { d.Quit() },
		},
	})
	// While the window is open Pintu is in the Dock and Cmd-Tab, so it can't
	// get lost behind the browser or Claude; closed, it's a menu-bar app.
	// (Set where Pintu opens and closes the window, not on Wails's
	// WindowShow/WindowHide events: those also fire when another app's
	// windows merely cover it, which took Pintu out of the Dock whenever you
	// clicked elsewhere.)
	if !opts.Quiet {
		d.app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) { d.ShowMain("") })
	}
	// Closing the window hides it; Pintu keeps running in the tray.
	d.main.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if d.isQuitting() {
			return
		}
		d.hideMain()
		e.Cancel()
	})

	// Wayland doesn't let a window be placed under the icon, so on Linux
	// there is no panel: a click on the icon opens the main window.
	if runtime.GOOS != "linux" {
		d.newPanel()
	}

	d.tray = d.app.SystemTray.New()
	d.setTrayIcon(false)
	d.tray.SetTooltip("Pintu")
	if runtime.GOOS == "linux" {
		d.tray.SetLabel("Pintu") // its name, in the desktop's settings
	}
	menu := d.app.NewMenu()
	menu.Add("Open Pintu").OnClick(func(*application.Context) { d.ShowMain("") })
	menu.AddSeparator()
	menu.Add("Quit Pintu").OnClick(func(*application.Context) { d.Quit() })
	d.tray.SetMenu(menu)
	d.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		if opts.BeforeShow != nil {
			opts.BeforeShow()
		}
		if opts.ShowMain {
			// First run: bring the window forward even when Pintu wasn't
			// launched by a click (a tray app isn't activated by default).
			d.ShowMain("")
		}
	})
	if runtime.GOOS == "linux" {
		// (The desktop itself opens the menu, with the right button.)
		d.tray.OnClick(func() { d.ShowMain("") })
	} else {
		d.tray.AttachWindow(d.panel).WindowOffset(6)
	}
	return d
}

// Run shows the tray and blocks until Pintu quits. It must run on the
// main goroutine.
func (d *App) Run() error {
	d.notes.listen()
	return d.app.Run()
}

// Updater is Wails's updater, which swaps in a new version and restarts.
func (d *App) Updater() *updater.Updater { return d.app.Updater }

// AboutToRestart lets the updater quit Pintu without the question that
// quitting asks while an app is unlocked. With false, it isn't restarting
// after all.
func (d *App) AboutToRestart(yes bool) {
	d.mu.Lock()
	d.quitting = yes
	d.mu.Unlock()
}

// HandOff has the Pintu that is already running show its window, and ends
// this one. It returns if that one can't be reached.
func HandOff(instanceID string) {
	if !haveSessionBus() {
		return
	}
	application.New(application.Options{Name: "Pintu", SingleInstance: &application.SingleInstanceOptions{
		UniqueID: instanceID,
		// From the app menu on Linux: what lets the window come forward.
		AdditionalData: map[string]string{"token": os.Getenv("XDG_ACTIVATION_TOKEN")},
	}})
}

// ShowMain brings the main window forward, optionally on a view
// ("settings", "dashboard").
func (d *App) ShowMain(view string) { d.showMain(view, "") }

// showMain also takes the token of the click that asked for the window
// (Linux, see useToken).
func (d *App) showMain(view, token string) {
	application.InvokeAsync(func() {
		if d.panel != nil {
			d.panel.Hide()
		}
		if view != "" {
			d.main.ExecJS(fmt.Sprintf("window.pintuShow && window.pintuShow(%q)", view))
		}
		d.mainOpen.Store(true)
		if d.opts.Quiet {
			d.main.Show()
			return
		}
		inDock(true)
		if runtime.GOOS != "linux" { // there, it shows every window
			d.app.Show()
		}
		useToken(d.main, token)
		d.main.Show()
		d.main.Focus()
		toFront()
	})
}

// BringBack puts the open window in front again, after something else took
// the focus on the owner's behalf: macOS's permission prompts, or System
// Settings once what it was opened for is on. (macOS then hands the focus
// to the app used before Pintu, whose windows cover Pintu's.)
func (d *App) BringBack() {
	if d.mainOpen.Load() {
		d.ShowMain("")
	}
}

// newPanel makes the panel under the tray icon.
func (d *App) newPanel() {
	d.panel = d.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:          "panel",
		Title:         "Pintu",
		Width:         panelWidth,
		Height:        panelHeight,
		URL:           "/panel",
		Frameless:     true,
		Hidden:        true,
		DisableResize: true,
		AlwaysOnTop:   true,
		HideOnEscape:  true,
		Mac: application.MacWindow{
			// A non-activating panel: showing it (for example when a request
			// arrives) never takes the keyboard from the app you're using.
			WindowClass: application.MacWindowClassPanel,
			PanelPreferences: application.MacPanelPreferences{
				FloatingPanel: true, NonActivating: true, BecomesKeyOnlyIfNeeded: true,
			},
			CornerRadius: 12,
		},
		Windows:          application.WindowsWindow{HiddenOnTaskbar: true},
		BackgroundColour: background(),
		KeyBindings: map[string]func(application.Window){
			"CmdOrCtrl+Q": func(application.Window) { d.Quit() },
		},
	})
	// The panel hides when you click elsewhere, except while it waits for
	// Touch ID: the system's dialog takes the focus, and the panel should
	// still be there to show the outcome (see HoldPanel).
	d.panel.OnWindowEvent(events.Common.WindowLostFocus, func(*application.WindowEvent) {
		if d.held.Load() == 0 {
			d.panel.Hide()
		}
	})
	// Opened by itself (a request arrived), the panel doesn't take the
	// keyboard, so it never had the focus to lose: a click elsewhere
	// closes it too (macOS).
	d.panel.OnWindowEvent(events.Common.WindowShow, func(*application.WindowEvent) {
		watchOutsideClicks(true, d.panel.NativeWindow(), func() {
			if d.held.Load() == 0 {
				application.InvokeAsync(func() { d.panel.Hide() })
			}
		})
	})
	d.panel.OnWindowEvent(events.Common.WindowHide, func(*application.WindowEvent) { watchOutsideClicks(false, nil, nil) })
	d.panel.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if d.isQuitting() {
			return
		}
		d.panel.Hide()
		e.Cancel()
	})
}

// hideMain closes the window (Pintu stays in the menu bar). On the main
// thread.
func (d *App) hideMain() {
	d.mainOpen.Store(false)
	d.main.Hide()
	if !d.opts.Quiet {
		inDock(false)
	}
}

// RequestArrived shows the tray panel for a new request, unless the main
// window is in front (the request is on screen already).
func (d *App) RequestArrived() {
	if runtime.GOOS == "linux" {
		// No panel under the icon there (see New), so say it.
		if d.notes != nil {
			go func() {
				if application.InvokeSyncWithResult(func() bool { return d.main.IsVisible() && d.main.IsFocused() }) {
					return
				}
				d.notes.bus.show(requestNote, "Claude is waiting for you", "Open Pintu to unlock or deny.", true)
			}()
		}
		return
	}
	application.InvokeAsync(func() {
		if d.main.IsVisible() && d.main.IsFocused() {
			return
		}
		d.panel.ExecJS("window.pintuRefresh && window.pintuRefresh()")
		d.tray.ShowWindow()
	})
}

// ShowPanel opens the tray panel under the icon.
func (d *App) ShowPanel() {
	if d.panel == nil {
		d.ShowMain("")
		return
	}
	application.InvokeAsync(func() {
		d.panel.ExecJS("window.pintuRefresh && window.pintuRefresh()")
		d.tray.ShowWindow()
	})
}

// QuitNow quits without asking (Pintu was told to stop, e.g. by a signal).
func (d *App) QuitNow() {
	d.setQuitting()
	application.InvokeAsync(func() { d.app.Quit() })
}

// HoldPanel keeps the panel up while on (Touch ID is being asked for).
func (d *App) HoldPanel(on bool) {
	if on {
		d.held.Add(1)
	} else {
		d.held.Add(-1)
	}
}

// HideMain hides the main window (as closing it does).
func (d *App) HideMain() { application.InvokeAsync(d.hideMain) }

// HidePanel hides the tray panel.
func (d *App) HidePanel() {
	if d.panel != nil {
		application.InvokeAsync(func() { d.panel.Hide() })
	}
}

// SetPanelHeight fits the panel to its content.
func (d *App) SetPanelHeight(h int) {
	if d.panel == nil {
		return
	}
	h = min(max(h, 160), 640)
	d.opts.Logger.Debug("panel size", "height", h)
	application.InvokeAsync(func() { d.panel.SetSize(panelWidth, h) })
}

func (d *App) setTrayIcon(open bool) {
	if runtime.GOOS == "darwin" {
		d.tray.SetTemplateIcon(d.opts.TrayIcon(open))
	} else {
		d.tray.SetIcon(d.opts.TrayIcon(open))
	}
}

// Pill is what the menu bar shows while an app is unlocked (macOS): an
// amber pill with the open door and the time until Pintu locks itself
// ("4m"), pulsing while Claude is using the computer.
type Pill struct {
	Left  string // time left, "" for none
	Pulse bool
}

// SetUnlocked shows the menu bar unlocked (the amber pill on macOS, the
// open door elsewhere) or locked (the closed door).
func (d *App) SetUnlocked(open bool, p Pill) {
	d.mu.Lock()
	changed := d.unlocked != open || (open && d.pill != p)
	d.unlocked, d.pill = open, p
	d.mu.Unlock()
	if !changed {
		return
	}
	application.InvokeAsync(func() {
		if open && pillSupported && len(d.opts.PillDoor) > 0 {
			showPill(d.opts.PillDoor, p.Left, p.Pulse)
			return
		}
		hidePill()
		d.setTrayIcon(open)
	})
}

// SetPending shows how many requests are waiting, next to the tray icon.
func (d *App) SetPending(n int, headline string) {
	d.mu.Lock()
	d.pending = n
	open, p := d.unlocked, d.pill
	d.mu.Unlock()
	if n == 0 && d.notes != nil && d.notes.bus != nil {
		go d.notes.bus.close(requestNote) // answered, here or elsewhere
	}
	application.InvokeAsync(func() {
		if runtime.GOOS == "linux" {
			// The label is the icon's name there, not shown next to it.
			if n > 0 {
				headline = fmt.Sprintf("%d waiting for approval", n)
			}
			d.tray.SetTooltip(headline)
		} else if n > 0 {
			d.tray.SetLabel(fmt.Sprint(n))
			d.tray.SetTooltip(fmt.Sprintf("Pintu: %d waiting for approval", n))
		} else {
			d.tray.SetLabel("")
			d.tray.SetTooltip("Pintu · " + headline)
		}
		if open && pillSupported && len(d.opts.PillDoor) > 0 {
			showPill(d.opts.PillDoor, p.Left, p.Pulse) // the count moves the pill: realign its pulse
		}
	})
}

// OpenURL opens a link in the default browser.
func (d *App) OpenURL(u string) error { return d.app.Browser.OpenURL(u) }

// Copy puts text on the clipboard.
func (d *App) Copy(text string) error {
	if !d.app.Clipboard.SetText(text) {
		return fmt.Errorf("couldn't copy to the clipboard")
	}
	return nil
}

// Autostart reports whether Pintu opens at login.
func (d *App) Autostart() (bool, error) {
	if d.opts.AutostartID == "" {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.fakeAutostart, nil
	}
	return d.app.Autostart.IsEnabled()
}

// SetAutostart turns opening at login on or off.
func (d *App) SetAutostart(on bool) error {
	if d.opts.AutostartID == "" {
		d.mu.Lock()
		d.fakeAutostart = on
		d.mu.Unlock()
		return nil
	}
	if on {
		err := d.app.Autostart.EnableWithOptions(application.AutostartOptions{Identifier: d.opts.AutostartID})
		if err == nil {
			dressAutostart(d.opts.AutostartID)
		}
		return err
	}
	return d.app.Autostart.Disable()
}

// Quit quits Pintu, asking first if ConfirmQuit says so. The question is
// asked from a goroutine: the dialog itself runs on the main thread.
func (d *App) Quit() {
	go func() {
		if d.shouldQuit() {
			d.setQuitting()
			d.app.Quit()
		}
	}()
}

func (d *App) shouldQuit() bool {
	if d.isQuitting() || d.opts.ConfirmQuit == nil {
		return true
	}
	title, message, ok := d.opts.ConfirmQuit()
	if title == "" {
		return true
	}
	answer := make(chan bool, 1)
	dlg := d.app.Dialog.Question().SetTitle(title).SetMessage(message)
	yes := dlg.AddButton(ok)
	yes.OnClick(func() { answer <- true })
	no := dlg.AddButton("Cancel")
	no.OnClick(func() { answer <- false })
	dlg.SetDefaultButton(no)
	dlg.SetCancelButton(no)
	dlg.Show()
	select {
	case v := <-answer:
		if v {
			d.setQuitting()
		}
		return v
	case <-time.After(10 * time.Minute):
		return false
	}
}

func (d *App) isQuitting() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.quitting
}

func (d *App) setQuitting() {
	d.mu.Lock()
	d.quitting = true
	d.mu.Unlock()
}

// Exec runs JavaScript in a window ("main" or "panel"); for tests.
func (d *App) Exec(window, js string) {
	w := d.main
	if window == "panel" {
		w = d.panel
	}
	application.InvokeAsync(func() { w.ExecJS(js) })
}

// background is the page colour, so a window never flashes white (or light
// in dark mode) before its content is painted.
func background() application.RGBA {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("/usr/bin/defaults", "read", "-g", "AppleInterfaceStyle").Output(); err == nil && strings.TrimSpace(string(out)) == "Dark" {
			return application.NewRGB(0x13, 0x12, 0x10)
		}
	}
	if prefersDark() {
		return application.NewRGB(0x1c, 0x1c, 0x1e)
	}
	if runtime.GOOS == "linux" {
		return application.NewRGB(0xf5, 0xf5, 0xf4)
	}
	return application.NewRGB(0xf4, 0xf1, 0xea)
}
