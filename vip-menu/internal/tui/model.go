package tui

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/azziz1601/vip/vip-menu/internal/accounts"
	"github.com/azziz1601/vip/vip-menu/internal/sysinfo"
	"github.com/azziz1601/vip/vip-menu/internal/sysops"
)

type viewID int

const (
	viewDashboard viewID = iota
	viewProtoMenu
	viewSystem
	viewServices
	viewSlowDNS
	viewBackup
	viewAutoReboot
	viewAutokill
	viewForm
	viewPickUser
	viewConfirm
	viewLoading
	viewReport
)

type pickAction int

const (
	pickDetail pickAction = iota
	pickRenew
	pickDelete
	pickChangeIP
	pickChangeQuota
	pickLock
	pickUnlock
)

type formMode int

const (
	formCreateSSH formMode = iota
	formCreateXray
	formTrialSSH
	formTrialXray
	formRenewAccount
	formChangeIPLimit
	formChangeQuotaGB
	formChangeDomain
	formSetSlowDNSNS
	formBotNotif
	formLimitSpeed
	formAutoBackup
	formRestoreBackup
)

type formField struct {
	Label       string
	Value       string
	Placeholder string
	Numeric     bool
	AlnumOnly   bool
}

type menuItem struct {
	Key   string
	Label string
	Run   func(m *Model) tea.Cmd
}

type execFinishedMsg struct{ err error }
type clearNoticeMsg struct{ seq int }
type loadTickMsg struct{ seq int }
type shimmerTickMsg struct{}
type opResultMsg struct {
	seq    int
	title  string
	body   string
	notice string
	isErr  bool
	back         viewID
	inTUI        bool
	isXrayLogins bool
	xrayLogins   []accounts.XrayUserLogin
}

type Model struct {
	version string
	view    viewID
	proto   accounts.Protocol
	cursor  int
	width   int
	height  int
	snap    sysinfo.Snapshot
	notice    string
	noticeSeq int

	fMode      formMode
	fTitle     string
	fFields    []formField
	fFocus     int
	fTargetUsr string
	fBack      viewID

	pAction pickAction
	pUsers  []sysinfo.Account
	pOffset int
	pQuery  string

	cTitle  string
	cPrompt string
	cBack   viewID
	cRun    func(m *Model) tea.Cmd

	loadLabel string
	loadFrame int
	loadSeq   int

	rTitle   string
	rLines   []string
	rOffset  int
	rBack       viewID
	rRefresh    func(m *Model) tea.Cmd
	rIsXray     bool
	rXrayLogins []accounts.XrayUserLogin
	rDetail     bool
	shimmerFrame int
}

var (
	colorLine    = lipgloss.Color("#475569")
	colorSubLine = lipgloss.Color("#334155")
	colorHeader  = lipgloss.Color("#1E293B")
	colorText    = lipgloss.Color("#CBD5E1")
	colorBright  = lipgloss.Color("#F1F5F9")
	colorLabel   = lipgloss.Color("#94A3B8")
	colorAccent  = lipgloss.Color("#93C5FD")
	colorOk      = lipgloss.Color("#86EFAC")
	colorWarn    = lipgloss.Color("#FDE68A")
	colorErr     = lipgloss.Color("#FCA5A5")
	colorMuted   = lipgloss.Color("#64748B")

	panelWidth = 52

	bannerStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorBright).
			Background(colorHeader).
			Width(panelWidth).
			Align(lipgloss.Center)

	ruleStyle    = lipgloss.NewStyle().Foreground(colorLine)
	subRuleStyle = lipgloss.NewStyle().Foreground(colorSubLine)

	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(colorBright)
	labelStyle = lipgloss.NewStyle().Foreground(colorLabel)
	textStyle  = lipgloss.NewStyle().Foreground(colorText)
	valStyle   = lipgloss.NewStyle().Foreground(colorBright)
	accStyle   = lipgloss.NewStyle().Foreground(colorAccent)
	okStyle    = lipgloss.NewStyle().Foreground(colorOk)
	warnStyle  = lipgloss.NewStyle().Foreground(colorWarn)
	errStyle   = lipgloss.NewStyle().Foreground(colorErr)
	mutedStyle = lipgloss.NewStyle().Foreground(colorMuted)

	selRowStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorBright).
			Background(colorSubLine)
)

func (m *Model) panelW() int {
	if m.width <= 0 {
		return panelWidth
	}
	w := m.width - 2
	if w < 44 {
		return 44
	}
	if w > 56 {
		return 56
	}
	return w
}

func (m *Model) mainLine() string { return ruleStyle.Render(strings.Repeat("─", m.panelW())) }
func (m *Model) thinLine() string { return subRuleStyle.Render(strings.Repeat("─", m.panelW())) }

func renderMiniBar(pct, width int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := (pct * width) / 100
	if filled == 0 && pct > 0 {
		filled = 1
	}
	fillStyle := accStyle
	if pct >= 90 {
		fillStyle = errStyle
	} else if pct >= 75 {
		fillStyle = warnStyle
	}
	return fillStyle.Render(strings.Repeat("█", filled)) +
		mutedStyle.Render(strings.Repeat("░", width-filled)) +
		mutedStyle.Render(fmt.Sprintf(" %d%%", pct))
}

var (
	cometTrailStyles = []lipgloss.Style{
		lipgloss.NewStyle().Foreground(lipgloss.Color("#E0F2FE")),
		lipgloss.NewStyle().Foreground(lipgloss.Color("#93C5FD")),
		lipgloss.NewStyle().Foreground(lipgloss.Color("#60A5FA")),
		lipgloss.NewStyle().Foreground(lipgloss.Color("#475569")),
		lipgloss.NewStyle().Foreground(lipgloss.Color("#334155")),
	}
	cometIdleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#334155"))
)

func renderLoadingBar(frame, cells int) string {
	if cells < 8 {
		cells = 8
	}
	if cells > 14 {
		cells = 14
	}
	maxPos := cells - 1
	cycle := maxPos * 2
	step := frame % cycle
	pos := step
	dir := 1
	if step > maxPos {
		pos = cycle - step
		dir = -1
	}
	var b strings.Builder
	for i := 0; i < cells; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		// Distance behind the moving head along its travel direction
		dist := (pos - i) * dir
		if dist >= 0 && dist < len(cometTrailStyles) {
			glyph := "■"
			if dist >= 3 {
				glyph = "▪"
			}
			b.WriteString(cometTrailStyles[dist].Render(glyph))
		} else {
			b.WriteString(cometIdleStyle.Render("⬝"))
		}
	}
	return b.String()
}

func NewModel(version string) *Model {
	return &Model{
		version: version,
		view:    viewDashboard,
		snap:    sysinfo.Collect(),
	}
}

func shimmerTickCmd() tea.Cmd {
	return tea.Tick(55*time.Millisecond, func(time.Time) tea.Msg {
		return shimmerTickMsg{}
	})
}

func (m *Model) Init() tea.Cmd { return shimmerTickCmd() }

func (m *Model) currentAccounts() []sysinfo.Account {
	switch m.proto {
	case accounts.ProtoSSH:
		return m.snap.SSHAccounts
	case accounts.ProtoVMess:
		return m.snap.VMessAccs
	case accounts.ProtoVLESS:
		return m.snap.VLESSAccs
	case accounts.ProtoTrojan:
		return m.snap.TrojanAccs
	default:
		return nil
	}
}

func (m *Model) itemsForCurrentView() []menuItem {
	switch m.view {
	case viewDashboard:
		return []menuItem{
			{Key: "1", Label: "SSH", Run: openProto(accounts.ProtoSSH)},
			{Key: "2", Label: "VMess", Run: openProto(accounts.ProtoVMess)},
			{Key: "3", Label: "VLESS", Run: openProto(accounts.ProtoVLESS)},
			{Key: "4", Label: "Trojan", Run: openProto(accounts.ProtoTrojan)},
			{Key: "5", Label: "System", Run: goView(viewSystem)},
			{Key: "6", Label: "Services", Run: goView(viewServices)},
			{Key: "7", Label: "SlowDNS", Run: goView(viewSlowDNS)},
			{Key: "8", Label: "Update", Run: runUpdateClean()},
			{Key: "9", Label: "Backup", Run: goView(viewBackup)},
			{Key: "0", Label: "Exit", Run: func(m *Model) tea.Cmd { return tea.Quit }},
		}
	case viewProtoMenu:
		if m.proto == accounts.ProtoSSH {
			return []menuItem{
				{Key: "1", Label: "Create Account", Run: startCreateForm()},
				{Key: "2", Label: "Trial Account", Run: startTrialForm()},
				{Key: "3", Label: "Renew Account", Run: openPicker(pickRenew)},
				{Key: "4", Label: "Active Logins", Run: runCheckLogins()},
				{Key: "5", Label: "Member List", Run: runListMembers()},
				{Key: "6", Label: "Delete Account", Run: openPicker(pickDelete)},
				{Key: "7", Label: "Clean Expired", Run: confirmAction("CLEAN EXPIRED SSH", "Remove all expired SSH accounts?", viewProtoMenu, runReport("EXPIRED SSH ACCOUNTS", accounts.CleanExpiredSSH, viewProtoMenu))},
				{Key: "8", Label: "Edit IP Limit", Run: openPicker(pickChangeIP)},
				{Key: "9", Label: "Lock Account", Run: openPicker(pickLock)},
				{Key: "a", Label: "Unlock Account", Run: openPicker(pickUnlock)},
				{Key: "b", Label: "Account Config", Run: openPicker(pickDetail)},
				{Key: "c", Label: "Autokill", Run: goView(viewAutokill)},
				{Key: "d", Label: "Multi Login Check", Run: runTUIReport("MULTI LOGIN CHECK", sysops.MultiLoginSSH, viewProtoMenu)},
				{Key: "0", Label: "Back", Run: goView(viewDashboard)},
			}
		}
		return []menuItem{
			{Key: "1", Label: "Create Account", Run: startCreateForm()},
			{Key: "2", Label: "Trial Account", Run: startTrialForm()},
			{Key: "3", Label: "Delete Account", Run: openPicker(pickDelete)},
			{Key: "4", Label: "Renew Account", Run: openPicker(pickRenew)},
			{Key: "5", Label: "Active Logins", Run: runCheckLogins()},
			{Key: "6", Label: "Account Config", Run: openPicker(pickDetail)},
			{Key: "7", Label: "Edit IP Limit", Run: openPicker(pickChangeIP)},
			{Key: "8", Label: "Edit Quota", Run: openPicker(pickChangeQuota)},
			{Key: "9", Label: "Member List", Run: runListMembers()},
			{Key: "a", Label: "Lock Account", Run: openPicker(pickLock)},
			{Key: "b", Label: "Unlock Account", Run: openPicker(pickUnlock)},
			{Key: "0", Label: "Back", Run: goView(viewDashboard)},
		}
	case viewSystem:
		return []menuItem{
			{Key: "1", Label: "Clean Expired Accounts", Run: confirmAction("CLEAN EXPIRED", "Remove all expired SSH and Xray accounts?", viewSystem, runReport("CLEAN EXPIRED", accounts.CleanAllExpired, viewSystem))},
			{Key: "2", Label: "Clear Cache & Logs", Run: confirmAction("CLEAR CACHE & LOGS", "Clear system cache and truncate service logs?", viewSystem, runReport("CLEAR CACHE & LOGS", accounts.ClearCacheAndLogs, viewSystem))},
			{Key: "3", Label: "Bandwidth Monitor", Run: runReport("BANDWIDTH", sysops.BandwidthReport, viewSystem)},
			{Key: "4", Label: "Speedtest", Run: runReport("SPEEDTEST", sysops.RunSpeedtest, viewSystem)},
			{Key: "5", Label: "Limit Speed", Run: openSysForm(formLimitSpeed, "LIMIT SPEED", []formField{
				{Label: "Download Mbps", Value: "", Placeholder: "0", Numeric: true},
				{Label: "Upload Mbps  ", Value: "", Placeholder: "0", Numeric: true},
			}, viewSystem)},
			{Key: "6", Label: "Change Domain", Run: openSysForm(formChangeDomain, "CHANGE DOMAIN", []formField{
				{Label: "New Domain   ", Value: ""},
			}, viewSystem)},
			{Key: "7", Label: "Renew SSL Certificate", Run: runReport("RENEW SSL", sysops.RenewSSL, viewSystem)},
			{Key: "8", Label: "Auto Reboot", Run: goView(viewAutoReboot)},
			{Key: "9", Label: "Bot Notifications", Run: openSysForm(formBotNotif, "TELEGRAM NOTIFICATIONS", []formField{
				{Label: "Bot Token    ", Value: ""},
				{Label: "Chat ID      ", Value: ""},
			}, viewSystem)},
			{Key: "a", Label: "Port Information", Run: runReport("PORTS", sysops.PortInfo, viewSystem)},
			{Key: "0", Label: "Back", Run: goView(viewDashboard)},
		}
	case viewAutoReboot:
		return []menuItem{
			{Key: "1", Label: "Daily at 05:00", Run: runReport("AUTO REBOOT", func() string { return sysops.SetAutoReboot("0 5 * * *") }, viewSystem)},
			{Key: "2", Label: "Every 12 Hours", Run: runReport("AUTO REBOOT", func() string { return sysops.SetAutoReboot("0 */12 * * *") }, viewSystem)},
			{Key: "3", Label: "Weekly on Sunday", Run: runReport("AUTO REBOOT", func() string { return sysops.SetAutoReboot("0 5 * * 0") }, viewSystem)},
			{Key: "4", Label: "Disable Auto Reboot", Run: runReport("AUTO REBOOT", func() string { return sysops.SetAutoReboot("off") }, viewSystem)},
			{Key: "0", Label: "Back", Run: goView(viewSystem)},
		}
	case viewAutokill:
		return []menuItem{
			{Key: "1", Label: "Every 5 Minutes", Run: runReport("AUTOKILL", func() string { return sysops.SetAutokill(5) }, viewProtoMenu)},
			{Key: "2", Label: "Every 10 Minutes", Run: runReport("AUTOKILL", func() string { return sysops.SetAutokill(10) }, viewProtoMenu)},
			{Key: "3", Label: "Every 15 Minutes", Run: runReport("AUTOKILL", func() string { return sysops.SetAutokill(15) }, viewProtoMenu)},
			{Key: "4", Label: "Disable Autokill", Run: runReport("AUTOKILL", func() string { return sysops.SetAutokill(0) }, viewProtoMenu)},
			{Key: "0", Label: "Back", Run: goView(viewProtoMenu)},
		}
	case viewBackup:
		return []menuItem{
			{Key: "1", Label: "Backup to Telegram", Run: runReport("TELEGRAM BACKUP", sysops.BackupData, viewBackup)},
			{Key: "2", Label: "Auto Backup Setup", Run: openAutoBackupForm()},
			{Key: "3", Label: "Disable Auto Backup", Run: confirmAction("DISABLE AUTO BACKUP", "Stop daily Telegram auto backup?", viewBackup, runReport("AUTO BACKUP", func() string { return sysops.ToggleAutoBackup(false) }, viewBackup))},
			{Key: "4", Label: "Restore Data", Run: openSysForm(formRestoreBackup, "RESTORE BACKUP", []formField{
				{Label: "Archive Path ", Value: "/tmp/"},
			}, viewBackup)},
			{Key: "0", Label: "Back", Run: goView(viewDashboard)},
		}
	case viewServices:
		return []menuItem{
			{Key: "1", Label: "Reload Xray", Run: runServiceAction("xray", "reload")},
			{Key: "2", Label: "Restart Xray", Run: runServiceAction("xray", "restart")},
			{Key: "3", Label: "Reload Nginx", Run: runServiceAction("nginx", "reload")},
			{Key: "4", Label: "Reload HAProxy", Run: runServiceAction("haproxy", "reload")},
			{Key: "5", Label: "Restart WebSocket", Run: runServiceAction("ws", "restart")},
			{Key: "6", Label: "Restart Dropbear", Run: runServiceAction("dropbear", "restart")},
			{Key: "7", Label: "Restart SlowDNS", Run: runServiceAction("slowdns", "restart")},
			{Key: "8", Label: "Restart Quota Service", Run: runServiceAction("zevpn-limit", "restart")},
			{Key: "0", Label: "Back", Run: goView(viewDashboard)},
		}
	case viewSlowDNS:
		return []menuItem{
			{Key: "1", Label: "Set Nameserver", Run: openSysForm(formSetSlowDNSNS, "SET SLOWDNS NAMESERVER", []formField{
				{Label: "Nameserver   ", Value: "", Placeholder: "ns.domain.com"},
			}, viewSlowDNS)},
			{Key: "2", Label: "Start SlowDNS", Run: runSlowDNSToggle(true)},
			{Key: "3", Label: "Stop SlowDNS", Run: confirmAction("STOP SLOWDNS", "Stop and disable SlowDNS service?", viewSlowDNS, runSlowDNSToggle(false))},
			{Key: "4", Label: "Restart SlowDNS", Run: runServiceAction("slowdns", "restart")},
			{Key: "0", Label: "Back", Run: goView(viewDashboard)},
		}
	}
	return nil
}

func openAutoBackupForm() func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		token, chatID := sysops.ReadBotConfig()
		m.view = viewForm
		m.fMode = formAutoBackup
		m.fTitle = "TELEGRAM AUTO BACKUP"
		m.fBack = viewBackup
		m.fFields = []formField{
			{Label: "Bot Token    ", Value: token},
			{Label: "Chat ID      ", Value: chatID},
			{Label: "Daily Hour   ", Value: "2", Numeric: true},
		}
		m.fFocus = 0
		m.notice = ""
		return nil
	}
}

func (m *Model) setNotice(text string) tea.Cmd {
	m.notice = text
	m.noticeSeq++
	seq := m.noticeSeq
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg {
		return clearNoticeMsg{seq: seq}
	})
}

func (m *Model) startAsync(label string, back viewID, fn func() opResultMsg) tea.Cmd {
	m.view = viewLoading
	m.loadLabel = label
	m.loadFrame = 0
	m.loadSeq++
	m.notice = ""
	seq := m.loadSeq
	tickCmd := tea.Tick(65*time.Millisecond, func(time.Time) tea.Msg {
		return loadTickMsg{seq: seq}
	})
	workCmd := func() tea.Msg {
		res := fn()
		res.seq = seq
		res.back = back
		return res
	}
	return tea.Batch(tickCmd, workCmd)
}

func confirmAction(title, prompt string, back viewID, onConfirm func(m *Model) tea.Cmd) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.view = viewConfirm
		m.cTitle = title
		m.cPrompt = prompt
		m.cBack = back
		m.cRun = onConfirm
		m.notice = ""
		return nil
	}
}

func goView(v viewID) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.view = v
		m.cursor = 0
		m.notice = ""
		m.snap = sysinfo.Collect()
		return nil
	}
}

func openProto(p accounts.Protocol) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.proto = p
		m.view = viewProtoMenu
		m.cursor = 0
		m.notice = ""
		m.snap = sysinfo.Collect()
		return nil
	}
}

func openSysForm(mode formMode, title string, fields []formField, back viewID) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.fMode = mode
		m.fTitle = title
		m.fFields = fields
		m.fFocus = 0
		m.fBack = back
		m.notice = ""
		m.view = viewForm
		return nil
	}
}

func startCreateForm() func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.view = viewForm
		m.fFocus = 0
		m.fBack = viewProtoMenu
		m.notice = ""
		if m.proto == accounts.ProtoSSH {
			m.fMode = formCreateSSH
			m.fTitle = "CREATE SSH ACCOUNT"
			m.fFields = []formField{
				{Label: "Username     ", Value: "", Placeholder: "letters & numbers", AlnumOnly: true},
				{Label: "Password     ", Value: "", Placeholder: "blank = random 6-10"},
				{Label: "IP Limit     ", Value: "", Placeholder: "2", Numeric: true},
				{Label: "Days Active  ", Value: "", Placeholder: "30", Numeric: true},
			}
		} else {
			m.fMode = formCreateXray
			m.fTitle = "CREATE " + strings.ToUpper(string(m.proto)) + " ACCOUNT"
			uuidLabel := "UUID         "
			if m.proto == accounts.ProtoTrojan {
				uuidLabel = "Password/UUID"
			}
			m.fFields = []formField{
				{Label: "Username     ", Value: "", Placeholder: "letters & numbers", AlnumOnly: true},
				{Label: uuidLabel, Value: "", Placeholder: "blank = auto UUID"},
				{Label: "IP Limit     ", Value: "", Placeholder: "2", Numeric: true},
				{Label: "Quota GB     ", Value: "", Placeholder: "100", Numeric: true},
				{Label: "Days Active  ", Value: "", Placeholder: "30", Numeric: true},
			}
		}
		return nil
	}
}

func startTrialForm() func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.view = viewForm
		m.fFocus = 0
		m.fBack = viewProtoMenu
		m.notice = ""
		if m.proto == accounts.ProtoSSH {
			m.fMode = formTrialSSH
			m.fTitle = "TRIAL SSH ACCOUNT"
			m.fFields = []formField{
				{Label: "Duration     ", Value: "", Placeholder: "30m or 1h"},
				{Label: "IP Limit     ", Value: "", Placeholder: "2", Numeric: true},
			}
		} else {
			m.fMode = formTrialXray
			m.fTitle = "TRIAL " + strings.ToUpper(string(m.proto)) + " ACCOUNT"
			m.fFields = []formField{
				{Label: "Duration     ", Value: "", Placeholder: "30m or 1h"},
				{Label: "IP Limit     ", Value: "", Placeholder: "2", Numeric: true},
				{Label: "Quota GB     ", Value: "", Placeholder: "1", Numeric: true},
			}
		}
		return nil
	}
}

func openPicker(act pickAction) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.snap = sysinfo.Collect()
		var list []sysinfo.Account
		if act == pickUnlock && m.proto != accounts.ProtoSSH {
			locked := accounts.ListLockedXrayUsers(m.proto)
			for _, u := range locked {
				list = append(list, sysinfo.Account{Username: u, Expired: "LOCKED", Protocol: string(m.proto)})
			}
		} else {
			list = m.currentAccounts()
		}
		if len(list) == 0 {
			if act == pickUnlock && m.proto != accounts.ProtoSSH {
				return m.setNotice(warnStyle.Render("No locked accounts"))
			}
			return m.setNotice(warnStyle.Render("No accounts found"))
		}
		m.pAction = act
		m.pUsers = list
		m.pOffset = 0
		m.pQuery = ""
		m.cursor = 0
		m.notice = ""
		m.view = viewPickUser
		return nil
	}
}

func runListMembers() func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.snap = sysinfo.Collect()
		accs := m.currentAccounts()
		names := make([]string, 0, len(accs))
		exps := make(map[string]string, len(accs))
		for _, a := range accs {
			names = append(names, a.Username)
			exps[a.Username] = a.Expired
		}
		body := accounts.ListMembers(m.proto, names, exps)
		m.rTitle = strings.ToUpper(string(m.proto)) + " MEMBERS"
		m.rIsXray = false
		m.rXrayLogins = nil
		m.rLines = strings.Split(strings.TrimRight(body, "\n"), "\n")
		m.rOffset = 0
		m.rBack = viewProtoMenu
		m.rRefresh = runListMembers()
		m.view = viewReport
		return nil
	}
}

func runCheckLogins() func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		proto := m.proto
		accs := m.currentAccounts()
		title := strings.ToUpper(string(proto)) + " ACTIVE LOGINS"
		m.rRefresh = runCheckLogins()
		return m.startAsync("Checking active logins...", viewProtoMenu, func() opResultMsg {
			if proto == accounts.ProtoSSH {
				return opResultMsg{title: title, body: accounts.CheckSSHLogins(), inTUI: true}
			}
			names := make([]string, 0, len(accs))
			for _, a := range accs {
				names = append(names, a.Username)
			}
			entries := accounts.CollectXrayLoginsFromLog(accounts.XrayAccessLog, names, proto)
			return opResultMsg{title: title, inTUI: true, isXrayLogins: true, xrayLogins: entries}
		})
	}
}

func runTUIReport(title string, fn func() string, back viewID) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		label := "Running " + strings.ToLower(title) + "..."
		m.rRefresh = runTUIReport(title, fn, back)
		return m.startAsync(label, back, func() opResultMsg {
			body := fn()
			return opResultMsg{title: title, body: body, inTUI: true}
		})
	}
}

func runReport(title string, fn func() string, back viewID) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		label := "Running " + strings.ToLower(title) + "..."
		m.rRefresh = nil
		return m.startAsync(label, back, func() opResultMsg {
			body := fn()
			return opResultMsg{title: title, body: body, inTUI: true}
		})
	}
}

func runUpdateClean() func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		script := `printf "\033[3J\033[2J\033[H"
printf "\033[1;38;2;241;245;249mSYSTEM UPDATE\033[0m\n\033[38;2;71;85;105m────────────────────────────────────────────────\033[0m\n"
printf "\033[38;2;203;213;225mChecking latest release...\033[0m\n"
SHA=$(curl -fsSL -H "Accept: application/vnd.github.sha" "https://api.github.com/repos/azziz1601/vip/commits/main" 2>/dev/null | tr -dc 'a-fA-F0-9')
REF="${SHA:-main}"
printf "\033[38;2;203;213;225mApplying update...\033[0m\n"
if curl -fsSL -H "Cache-Control: no-cache" "https://raw.githubusercontent.com/azziz1601/vip/${REF}/update.sh?t=$(date +%s)" -o /tmp/update.sh; then
  chmod +x /tmp/update.sh
  VIP_MENU_NESTED=1 bash /tmp/update.sh </dev/null >/dev/null 2>&1
  rm -f /tmp/update.sh
  printf "\033[38;2;134;239;172mUpdate complete.\033[0m\n"
else
  printf "\033[38;2;252;165;165mUpdate failed.\033[0m\n"
fi
printf "\n\033[38;2;100;116;139mPress Enter to return...\033[0m"
read -r _ || true
printf "\033[3J\033[2J\033[H"`
		cmd := exec.Command("bash", "-c", script)
		return tea.ExecProcess(cmd, func(err error) tea.Msg { return execFinishedMsg{err: nil} })
	}
}

func runServiceAction(service, action string) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		back := m.view
		verb := strings.ToUpper(action[:1]) + action[1:] + "ing"
		return m.startAsync(fmt.Sprintf("%s %s...", verb, service), back, func() opResultMsg {
			if err := exec.Command("systemctl", action, service).Run(); err != nil {
				return opResultMsg{notice: fmt.Sprintf("Failed to %s %s", action, service), isErr: true}
			}
			return opResultMsg{notice: fmt.Sprintf("Service %s %sed", service, action)}
		})
	}
}

func runSlowDNSToggle(enable bool) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		label := "Stopping SlowDNS..."
		okMsg := "SlowDNS stopped and disabled"
		if enable {
			label = "Starting SlowDNS..."
			okMsg = "SlowDNS started and enabled"
		}
		return m.startAsync(label, viewSlowDNS, func() opResultMsg {
			if err := sysops.ToggleSlowDNS(enable); err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{notice: okMsg}
		})
	}
}

func styleTerminalBody(body string) string {
	const (
		ansiReset  = "\033[0m"
		ansiBright = "\033[1;38;2;241;245;249m"
		ansiLine   = "\033[38;2;71;85;105m"
		ansiLabel  = "\033[38;2;148;163;184m"
		ansiMuted  = "\033[38;2;100;116;139m"
		ansiText   = "\033[38;2;203;213;225m"
		ansiAccent = "\033[38;2;147;197;253m"
	)
	lines := strings.Split(body, "\n")
	var out strings.Builder
	for idx, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			// blank line
		} else if strings.HasPrefix(trimmed, "──") {
			out.WriteString(ansiLine + raw + ansiReset)
		} else if strings.HasPrefix(trimmed, "vmess://") || strings.HasPrefix(trimmed, "vless://") || strings.HasPrefix(trimmed, "trojan://") || strings.HasPrefix(trimmed, "https://") {
			out.WriteString(ansiAccent + raw + ansiReset)
		} else if strings.HasSuffix(trimmed, " :") || strings.HasSuffix(trimmed, ":") {
			out.WriteString(ansiLabel + raw + ansiReset)
		} else if colonIdx := strings.Index(raw, " : "); colonIdx > 0 {
			k := raw[:colonIdx]
			v := raw[colonIdx+3:]
			out.WriteString(ansiLabel + k + ansiMuted + " : " + ansiText + v + ansiReset)
		} else if trimmed == strings.ToUpper(trimmed) && len(trimmed) >= 3 && !strings.ContainsAny(trimmed, "0123456789/=") {
			out.WriteString(ansiBright + raw + ansiReset)
		} else {
			out.WriteString(ansiText + raw + ansiReset)
		}
		if idx < len(lines)-1 {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func showInTerminal(title, body string) tea.Cmd {
	f, err := os.CreateTemp("", "vip-out-*.txt")
	if err != nil {
		return nil
	}
	tmpPath := f.Name()
	_, _ = fmt.Fprintf(f, "\033[1;38;2;241;245;249m%s\033[0m\n\033[38;2;71;85;105m%s\033[0m\n%s\n",
		title, strings.Repeat("─", 48), styleTerminalBody(body))
	_ = f.Close()

	script := `printf "\033[3J\033[2J\033[H"; cat "$1"; rm -f "$1"; printf "\n\033[38;2;100;116;139mPress Enter to return...\033[0m"; read -r _ || true; printf "\033[3J\033[2J\033[H"`
	cmd := exec.Command("bash", "-c", script, "_", tmpPath)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return execFinishedMsg{err: nil}
	})
}

func (m *Model) pickerVisibleRows() int {
	rows := m.height - 13
	if m.height <= 0 {
		rows = 15
	}
	if rows < 6 {
		rows = 6
	}
	return rows
}

func (m *Model) filteredPickerUsers() []sysinfo.Account {
	if m.pQuery == "" {
		return m.pUsers
	}
	q := strings.ToLower(m.pQuery)
	out := make([]sysinfo.Account, 0, len(m.pUsers))
	for _, u := range m.pUsers {
		if strings.Contains(strings.ToLower(u.Username), q) {
			out = append(out, u)
		}
	}
	return out
}

func (m *Model) syncPickerViewport(total int) {
	vis := m.pickerVisibleRows()
	if total <= 0 {
		m.cursor = 0
		m.pOffset = 0
		return
	}
	if m.cursor >= total {
		m.cursor = total - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor < m.pOffset {
		m.pOffset = m.cursor
	} else if m.cursor >= m.pOffset+vis {
		m.pOffset = m.cursor - vis + 1
	}
	maxOff := total - vis
	if maxOff < 0 {
		maxOff = 0
	}
	if m.pOffset > maxOff {
		m.pOffset = maxOff
	}
	if m.pOffset < 0 {
		m.pOffset = 0
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.view == viewPickUser {
			m.syncPickerViewport(len(m.filteredPickerUsers()))
		}
		return m, nil

	case clearNoticeMsg:
		if msg.seq == m.noticeSeq {
			m.notice = ""
		}
		return m, nil

	case execFinishedMsg:
		m.snap = sysinfo.Collect()
		if msg.err != nil {
			return m, m.setNotice(errStyle.Render("Error: " + msg.err.Error()))
		}
		m.notice = ""
		return m, nil

	case shimmerTickMsg:
		m.shimmerFrame++
		return m, shimmerTickCmd()

	case loadTickMsg:
		if m.view == viewLoading && msg.seq == m.loadSeq {
			m.loadFrame++
			seq := m.loadSeq
			return m, tea.Tick(65*time.Millisecond, func(time.Time) tea.Msg {
				return loadTickMsg{seq: seq}
			})
		}
		return m, nil

	case opResultMsg:
		if msg.seq != m.loadSeq {
			return m, nil
		}
		m.snap = sysinfo.Collect()
		m.cursor = 0
		if msg.inTUI && (msg.body != "" || msg.isXrayLogins) {
			m.rTitle = msg.title
			m.rIsXray = msg.isXrayLogins
			m.rXrayLogins = msg.xrayLogins
			if !msg.isXrayLogins {
				m.rLines = strings.Split(strings.TrimRight(msg.body, "\n"), "\n")
			}
			m.rOffset = 0
			m.rBack = msg.back
			m.view = viewReport
			return m, nil
		}
		m.view = msg.back
		if msg.body != "" {
			return m, showInTerminal(msg.title, msg.body)
		}
		if msg.notice != "" {
			if msg.isErr {
				return m, m.setNotice(errStyle.Render(msg.notice))
			}
			return m, m.setNotice(okStyle.Render(msg.notice))
		}
		return m, nil

	case tea.KeyMsg:
		if m.view == viewLoading {
			return m, nil
		}
		if m.view == viewReport {
			return m.updateReport(msg)
		}
		if m.view == viewConfirm {
			return m.updateConfirm(msg)
		}
		if m.view == viewForm {
			return m.updateForm(msg)
		}
		if m.view == viewPickUser {
			return m.updatePicker(msg)
		}

		items := m.itemsForCurrentView()
		switch msg.String() {
		case "q":
			if m.view == viewDashboard {
				return m, tea.Quit
			}
			m.view = viewDashboard
			m.cursor = 0
			m.notice = ""
			return m, nil
		case "esc", "ctrl+c":
			if m.view == viewDashboard {
				if msg.String() == "ctrl+c" {
					return m, tea.Quit
				}
				return m, nil
			}
			if m.view == viewAutoReboot {
				m.view = viewSystem
			} else if m.view == viewAutokill {
				m.view = viewProtoMenu
			} else {
				m.view = viewDashboard
			}
			m.cursor = 0
			m.notice = ""
			return m, nil
		case "r":
			m.snap = sysinfo.Collect()
			return m, m.setNotice(okStyle.Render("Refreshed"))
		case "up", "k":
			m.notice = ""
			if m.cursor > 0 {
				m.cursor--
			} else if len(items) > 0 {
				m.cursor = len(items) - 1
			}
			return m, nil
		case "down", "j":
			m.notice = ""
			if len(items) > 0 {
				m.cursor = (m.cursor + 1) % len(items)
			}
			return m, nil
		case "enter":
			if m.cursor >= 0 && m.cursor < len(items) && items[m.cursor].Run != nil {
				return m, items[m.cursor].Run(m)
			}
			return m, nil
		default:
			key := strings.ToLower(msg.String())
			for idx, it := range items {
				if strings.ToLower(it.Key) == key && it.Run != nil {
					m.cursor = idx
					m.notice = ""
					return m, nil
				}
			}
		}
	}
	return m, nil
}

func (m *Model) reportVisibleRows() int {
	rows := m.height - 11
	if m.height <= 0 {
		return 18
	}
	if rows < 6 {
		return 6
	}
	return rows
}

func wrapToWidth(s string, maxW int) []string {
	if maxW < 8 || len(s) <= maxW {
		return []string{s}
	}
	var out []string
	for len(s) > maxW {
		out = append(out, s[:maxW])
		s = s[maxW:]
	}
	if len(s) > 0 {
		out = append(out, s)
	}
	return out
}

func (m *Model) buildXrayTableLines(w int) []string {
	if len(m.rXrayLogins) == 0 {
		return []string{mutedStyle.Render("No active sessions.")}
	}
	// Dynamic column widths based on terminal width `w`
	userW := 8
	for _, e := range m.rXrayLogins {
		if len(e.Username) > userW {
			userW = len(e.Username)
		}
	}
	if userW > 14 {
		userW = 14
	}
	limW := 6
	ipW := w - 2 - userW - 2 - limW - 2
	if ipW < 18 {
		ipW = 18
	}

	padUser := strings.Repeat(" ", userW)
	padLim := strings.Repeat(" ", limW)
	leftBlank := padUser + "  " + padLim + "  "

	lines := make([]string, 0, len(m.rXrayLogins)*2+3)
	lines = append(lines, labelStyle.Render("Active Users")+mutedStyle.Render(" : ")+valStyle.Render(strconv.Itoa(len(m.rXrayLogins))))
	lines = append(lines, "")
	hdr := fmt.Sprintf("%-*s  %-*s  %s", userW, "User", limW, "Limit", "IP Group")
	lines = append(lines, titleStyle.Render(hdr))
	lines = append(lines, subRuleStyle.Render(strings.Repeat("─", w-2)))

	for _, e := range m.rXrayLogins {
		uname := e.Username
		if len(uname) > userW {
			uname = uname[:userW-1] + "…"
		}
		limTxt := fmt.Sprintf("%d/%s", len(e.Groups), e.LimitStr)
		limStyled := okStyle.Render(fmt.Sprintf("%-*s", limW, limTxt))
		if e.Limit > 0 && len(e.Groups) > e.Limit {
			limStyled = errStyle.Render(fmt.Sprintf("%-*s", limW, limTxt))
		} else if e.LimitStr == "-" {
			limStyled = mutedStyle.Render(fmt.Sprintf("%-*s", limW, limTxt))
		}
		userStyled := valStyle.Render(fmt.Sprintf("%-*s", userW, uname))

		firstRow := true
		for _, g := range e.Groups {
			cntSuffix := fmt.Sprintf(" (%d)", len(g.IPs))
			chunks := wrapToWidth(g.Prefix+cntSuffix, ipW)
			for ci, ch := range chunks {
				var rightCell string
				if ci == len(chunks)-1 && strings.HasSuffix(ch, cntSuffix) {
					base := strings.TrimSuffix(ch, cntSuffix)
					rightCell = accStyle.Render(base) + mutedStyle.Render(cntSuffix)
				} else {
					rightCell = accStyle.Render(ch)
				}
				if firstRow {
					lines = append(lines, userStyled+"  "+limStyled+"  "+rightCell)
					firstRow = false
				} else {
					lines = append(lines, leftBlank+rightCell)
				}
			}
			if m.rDetail {
				for _, ip := range g.IPs {
					for ri, rch := range wrapToWidth(ip, ipW-2) {
						prefix := "· "
						if ri > 0 {
							prefix = "  "
						}
						lines = append(lines, leftBlank+mutedStyle.Render(prefix)+textStyle.Render(rch))
					}
				}
			}
		}
	}
	return lines
}

func (m *Model) activeReportTotal() int {
	if m.rIsXray {
		return len(m.buildXrayTableLines(m.panelW()))
	}
	return len(m.rLines)
}

func (m *Model) updateReport(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	vis := m.reportVisibleRows()
	maxOff := m.activeReportTotal() - vis
	if maxOff < 0 {
		maxOff = 0
	}
	switch msg.String() {
	case "esc", "ctrl+c", "q":
		m.view = m.rBack
		m.cursor = 0
		m.notice = ""
		return m, nil
	case "d":
		if m.rIsXray {
			m.rDetail = !m.rDetail
			m.rOffset = 0
		}
		return m, nil
	case "r":
		if m.rRefresh != nil {
			return m, m.rRefresh(m)
		}
	case "up", "k":
		if m.rOffset > 0 {
			m.rOffset--
		}
	case "down", "j":
		if m.rOffset < maxOff {
			m.rOffset++
		}
	case "pgup":
		m.rOffset -= vis
		if m.rOffset < 0 {
			m.rOffset = 0
		}
	case "pgdown":
		m.rOffset += vis
		if m.rOffset > maxOff {
			m.rOffset = maxOff
		}
	case "home", "g":
		m.rOffset = 0
	case "end", "G":
		m.rOffset = maxOff
	}
	return m, nil
}

func styleTUILine(raw string, w int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "──") {
		return subRuleStyle.Render(strings.Repeat("─", w))
	}
	if colonIdx := strings.Index(raw, " : "); colonIdx > 0 {
		k := raw[:colonIdx]
		v := raw[colonIdx+3:]
		return labelStyle.Render(k) + mutedStyle.Render(" : ") + textStyle.Render(v)
	}
	if strings.Contains(trimmed, "/20") || strings.Contains(trimmed, "/56") {
		return accStyle.Render(raw)
	}
	if strings.HasPrefix(trimmed, "PID ") || strings.HasPrefix(trimmed, "DROPBEAR ") || strings.HasPrefix(trimmed, "OPENSSH ") {
		return titleStyle.Render(raw)
	}
	if strings.Contains(trimmed, "ID  •") || strings.Contains(trimmed, "/ ID") {
		return valStyle.Render(raw)
	}
	return textStyle.Render(raw)
}

func (m *Model) updateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y":
		if m.cRun != nil {
			fn := m.cRun
			m.cRun = nil
			return m, fn(m)
		}
		m.view = m.cBack
		return m, nil
	case "n", "N", "esc", "ctrl+c":
		m.view = m.cBack
		m.cRun = nil
		return m, nil
	}
	return m, nil
}

func (m *Model) updateForm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.view = m.fBack
		m.cursor = 0
		m.notice = ""
		return m, nil
	case "up", "shift+tab":
		if m.fFocus > 0 {
			m.fFocus--
		}
		return m, nil
	case "down", "tab":
		if m.fFocus < len(m.fFields)-1 {
			m.fFocus++
		}
		return m, nil
	case "enter":
		if err := m.validateFormField(m.fFocus); err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		m.notice = ""
		if m.fFocus < len(m.fFields)-1 {
			m.fFocus++
			return m, nil
		}
		for i := range m.fFields {
			if err := m.validateFormField(i); err != nil {
				m.fFocus = i
				return m, m.setNotice(errStyle.Render(err.Error()))
			}
		}
		return m.submitForm()
	case "backspace":
		v := m.fFields[m.fFocus].Value
		if len(v) > 0 {
			m.fFields[m.fFocus].Value = v[:len(v)-1]
		}
		return m, nil
	default:
		if len(msg.Runes) > 0 {
			f := m.fFields[m.fFocus]
			for _, r := range msg.Runes {
				if f.Numeric && (r < '0' || r > '9') {
					continue
				}
				if f.AlnumOnly && !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
					continue
				}
				if r >= 32 && r <= 126 {
					m.fFields[m.fFocus].Value += string(r)
				}
			}
		}
	}
	return m, nil
}

func parseRequiredInt(raw, label string, minVal int) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("%s is required (number)", label)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < minVal {
		return 0, fmt.Errorf("%s must be a number >= %d", label, minVal)
	}
	return n, nil
}

func (m *Model) validateFormField(idx int) error {
	if idx < 0 || idx >= len(m.fFields) {
		return nil
	}
	v := strings.TrimSpace(m.fFields[idx].Value)
	switch m.fMode {
	case formCreateSSH:
		switch idx {
		case 0:
			if err := accounts.ValidateUsername(v); err != nil {
				return err
			}
			return accounts.UsernameExistsError(accounts.ProtoSSH, v)
		case 1:
			if strings.ContainsAny(m.fFields[idx].Value, " \t\r\n") {
				return fmt.Errorf("password cannot contain spaces")
			}
			return nil
		case 2:
			_, err := parseRequiredInt(v, "IP limit", 0)
			return err
		case 3:
			_, err := parseRequiredInt(v, "Active days", 1)
			return err
		}
	case formCreateXray:
		switch idx {
		case 0:
			if err := accounts.ValidateUsername(v); err != nil {
				return err
			}
			return accounts.UsernameExistsError(m.proto, v)
		case 1:
			return accounts.UUIDExistsError(m.proto, v)
		case 2:
			_, err := parseRequiredInt(v, "IP limit", 0)
			return err
		case 3:
			_, err := parseRequiredInt(v, "Quota GB", 0)
			return err
		case 4:
			_, err := parseRequiredInt(v, "Active days", 1)
			return err
		}
	case formTrialSSH:
		switch idx {
		case 0:
			_, _, err := accounts.ParseTrialDuration(v)
			return err
		case 1:
			_, err := parseRequiredInt(v, "IP limit", 0)
			return err
		}
	case formTrialXray:
		switch idx {
		case 0:
			_, _, err := accounts.ParseTrialDuration(v)
			return err
		case 1:
			_, err := parseRequiredInt(v, "IP limit", 0)
			return err
		case 2:
			_, err := parseRequiredInt(v, "Quota GB", 0)
			return err
		}
	case formRenewAccount:
		_, err := parseRequiredInt(v, "Days", 1)
		return err
	case formChangeIPLimit:
		_, err := parseRequiredInt(v, "IP limit", 0)
		return err
	case formChangeQuotaGB:
		_, err := parseRequiredInt(v, "Quota GB", 0)
		return err
	case formChangeDomain, formSetSlowDNSNS:
		if v == "" || strings.Contains(v, " ") || !strings.Contains(v, ".") {
			return fmt.Errorf("enter a valid domain name")
		}
	case formBotNotif:
		if v == "" || strings.Contains(v, " ") {
			return fmt.Errorf("field cannot be empty or contain spaces")
		}
	case formLimitSpeed:
		m.rRefresh = nil
		_, err := parseRequiredInt(v, "Speed Mbps", 0)
		return err
	case formAutoBackup:
		m.rRefresh = nil
		switch idx {
		case 0, 1:
			if v == "" || strings.Contains(v, " ") {
				return fmt.Errorf("field cannot be empty or contain spaces")
			}
		case 2:
			n, err := parseRequiredInt(v, "Daily hour", 0)
			if err != nil || n > 23 {
				return fmt.Errorf("daily hour must be 0-23")
			}
		}
	case formRestoreBackup:
		m.rRefresh = nil
		if v == "" {
			return fmt.Errorf("archive path is required")
		}
	}
	return nil
}

func (m *Model) submitForm() (tea.Model, tea.Cmd) {
	switch m.fMode {
	case formCreateSSH:
		user := accounts.NormalizeUsername(m.fFields[0].Value)
		pass := strings.TrimSpace(m.fFields[1].Value)
		if err := accounts.ValidateUsername(user); err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		if pass == "" {
			pass = accounts.RandomPasswordRange(6, 10)
		}
		ipLim, _ := strconv.Atoi(strings.TrimSpace(m.fFields[2].Value))
		days, _ := strconv.Atoi(strings.TrimSpace(m.fFields[3].Value))
		return m, m.startAsync("Creating SSH account "+user+"...", viewProtoMenu, func() opResultMsg {
			detail, err := accounts.CreateSSHAccount(accounts.SSHCreateParams{
				Username: user, Password: pass, Days: days, IPLimit: ipLim,
			})
			if err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{title: "SSH ACCOUNT CREATED", body: detail}
		})

	case formCreateXray:
		user := accounts.NormalizeUsername(m.fFields[0].Value)
		if err := accounts.ValidateUsername(user); err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		customUUID, err := accounts.ValidateCustomUUID(m.proto, m.fFields[1].Value)
		if err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		ipLim, _ := strconv.Atoi(strings.TrimSpace(m.fFields[2].Value))
		quotaGB, _ := strconv.Atoi(strings.TrimSpace(m.fFields[3].Value))
		days, _ := strconv.Atoi(strings.TrimSpace(m.fFields[4].Value))
		proto := m.proto
		pUpper := strings.ToUpper(string(proto))
		return m, m.startAsync(fmt.Sprintf("Creating %s account %s...", pUpper, user), viewProtoMenu, func() opResultMsg {
			detail, err := accounts.CreateXrayAccount(accounts.XrayCreateParams{
				Proto: proto, Username: user, UUID: customUUID, Days: days, QuotaGB: quotaGB, IPLimit: ipLim,
			})
			if err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{title: pUpper + " ACCOUNT CREATED", body: detail}
		})

	case formTrialSSH:
		dur, durLabel, err := accounts.ParseTrialDuration(m.fFields[0].Value)
		if err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		ipLim, _ := strconv.Atoi(strings.TrimSpace(m.fFields[1].Value))
		return m, m.startAsync("Creating SSH trial ("+durLabel+")...", viewProtoMenu, func() opResultMsg {
			detail, err := accounts.CreateSSHTrialAccount(dur, durLabel, ipLim)
			if err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{title: "SSH TRIAL ACCOUNT", body: detail}
		})

	case formTrialXray:
		dur, durLabel, err := accounts.ParseTrialDuration(m.fFields[0].Value)
		if err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		ipLim, _ := strconv.Atoi(strings.TrimSpace(m.fFields[1].Value))
		quotaGB, _ := strconv.Atoi(strings.TrimSpace(m.fFields[2].Value))
		proto := m.proto
		pUpper := strings.ToUpper(string(proto))
		return m, m.startAsync(fmt.Sprintf("Creating %s trial (%s)...", pUpper, durLabel), viewProtoMenu, func() opResultMsg {
			detail, err := accounts.CreateXrayTrialAccount(proto, dur, durLabel, ipLim, quotaGB)
			if err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{title: pUpper + " TRIAL ACCOUNT", body: detail}
		})

	case formRenewAccount:
		days, _ := strconv.Atoi(m.fFields[0].Value)
		if days <= 0 {
			return m, m.setNotice(errStyle.Render("days must be greater than 0"))
		}
		proto := m.proto
		target := m.fTargetUsr
		return m, m.startAsync("Renewing "+target+"...", viewProtoMenu, func() opResultMsg {
			var newExp string
			var err error
			if proto == accounts.ProtoSSH {
				newExp, err = accounts.RenewSSHAccount(target, days)
			} else {
				newExp, err = accounts.RenewXrayAccount(proto, target, days)
			}
			if err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{notice: fmt.Sprintf("Renewed %s until %s", target, newExp)}
		})

	case formChangeIPLimit:
		newLim, _ := strconv.Atoi(m.fFields[0].Value)
		proto := m.proto
		target := m.fTargetUsr
		return m, m.startAsync("Updating IP limit for "+target+"...", viewProtoMenu, func() opResultMsg {
			if err := accounts.ChangeIPLimit(proto, target, newLim); err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{notice: fmt.Sprintf("Updated IP limit for %s to %d", target, newLim)}
		})

	case formChangeQuotaGB:
		newQ, _ := strconv.Atoi(m.fFields[0].Value)
		proto := m.proto
		target := m.fTargetUsr
		return m, m.startAsync("Updating quota for "+target+"...", viewProtoMenu, func() opResultMsg {
			if err := accounts.ChangeQuotaGB(proto, target, newQ); err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{notice: fmt.Sprintf("Updated quota for %s to %d GB", target, newQ)}
		})

	case formChangeDomain:
		dom := strings.TrimSpace(m.fFields[0].Value)
		if dom == "" {
			return m, m.setNotice(errStyle.Render("domain is required"))
		}
		return m, m.startAsync("Updating domain to "+dom+"...", viewSystem, func() opResultMsg {
			if err := sysops.ChangeDomain(dom); err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{notice: "Domain updated to " + dom}
		})

	case formSetSlowDNSNS:
		ns := strings.ToLower(strings.TrimSpace(m.fFields[0].Value))
		return m, m.startAsync("Updating SlowDNS NS to "+ns+"...", viewSlowDNS, func() opResultMsg {
			if err := sysops.SetSlowDNSNameserver(ns); err != nil {
				return opResultMsg{notice: err.Error(), isErr: true}
			}
			return opResultMsg{notice: "Nameserver updated to " + ns}
		})

	case formBotNotif:
		if err := sysops.ConfigureBotNotif(m.fFields[0].Value, m.fFields[1].Value); err != nil {
			return m, m.setNotice(errStyle.Render(err.Error()))
		}
		m.view = viewSystem
		m.cursor = 0
		return m, m.setNotice(okStyle.Render("Telegram notifications saved"))

	case formLimitSpeed:
		down, _ := strconv.Atoi(m.fFields[0].Value)
		up, _ := strconv.Atoi(m.fFields[1].Value)
		return m, m.startAsync("Applying speed limit...", viewSystem, func() opResultMsg {
			return opResultMsg{title: "LIMIT SPEED", body: sysops.SetLimitSpeed(down, up), inTUI: true}
		})

	case formAutoBackup:
		tok := m.fFields[0].Value
		cid := m.fFields[1].Value
		hour, err := strconv.Atoi(strings.TrimSpace(m.fFields[2].Value))
		if err != nil {
			hour = 2
		}
		return m, m.startAsync("Configuring Telegram backup...", viewBackup, func() opResultMsg {
			return opResultMsg{title: "AUTO BACKUP", body: sysops.SetupTelegramAutoBackup(tok, cid, hour), inTUI: true}
		})

	case formRestoreBackup:
		path := m.fFields[0].Value
		return m, m.startAsync("Restoring backup archive...", viewBackup, func() opResultMsg {
			return opResultMsg{title: "RESTORE", body: sysops.RestoreData(path), inTUI: true}
		})
	}
	return m, nil
}

func (m *Model) updatePicker(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	filtered := m.filteredPickerUsers()
	total := len(filtered)
	vis := m.pickerVisibleRows()

	switch msg.String() {
	case "esc", "ctrl+c":
		if m.pQuery != "" {
			m.pQuery = ""
			m.cursor = 0
			m.pOffset = 0
			return m, nil
		}
		m.view = viewProtoMenu
		m.cursor = 0
		m.notice = ""
		return m, nil
	case "backspace":
		if len(m.pQuery) > 0 {
			m.pQuery = m.pQuery[:len(m.pQuery)-1]
			m.cursor = 0
			m.pOffset = 0
		}
		return m, nil
	case "up":
		if total > 0 {
			if m.cursor > 0 {
				m.cursor--
			} else {
				m.cursor = total - 1
			}
			m.syncPickerViewport(total)
		}
		return m, nil
	case "down":
		if total > 0 {
			m.cursor = (m.cursor + 1) % total
			m.syncPickerViewport(total)
		}
		return m, nil
	case "pgup":
		if total > 0 {
			m.cursor -= vis
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.syncPickerViewport(total)
		}
		return m, nil
	case "pgdown":
		if total > 0 {
			m.cursor += vis
			if m.cursor >= total {
				m.cursor = total - 1
			}
			m.syncPickerViewport(total)
		}
		return m, nil
	case "home":
		m.cursor = 0
		m.syncPickerViewport(total)
		return m, nil
	case "end":
		if total > 0 {
			m.cursor = total - 1
			m.syncPickerViewport(total)
		}
		return m, nil
	case "enter":
		if m.cursor < 0 || m.cursor >= total {
			return m, nil
		}
		target := filtered[m.cursor].Username
		switch m.pAction {
		case pickDetail:
			var detail string
			var err error
			if m.proto == accounts.ProtoSSH {
				detail, err = accounts.GetSSHAccountDetail(target)
			} else {
				detail, err = accounts.GetXrayAccountDetail(m.proto, target)
			}
			if err != nil {
				m.view = viewProtoMenu
				return m, m.setNotice(errStyle.Render(err.Error()))
			}
			m.view = viewProtoMenu
			m.cursor = 0
			return m, showInTerminal(strings.ToUpper(string(m.proto))+" CONFIG — "+target, detail)

		case pickRenew:
			m.fMode = formRenewAccount
			m.fTargetUsr = target
			m.fBack = viewProtoMenu
			m.fTitle = fmt.Sprintf("RENEW %s — %s", strings.ToUpper(string(m.proto)), target)
			m.fFields = []formField{{Label: "Add Days     ", Value: "", Placeholder: "30", Numeric: true}}
			m.fFocus = 0
			m.notice = ""
			m.view = viewForm
			return m, nil

		case pickChangeIP:
			m.fMode = formChangeIPLimit
			m.fTargetUsr = target
			m.fBack = viewProtoMenu
			m.fTitle = fmt.Sprintf("EDIT IP LIMIT — %s", target)
			m.fFields = []formField{{Label: "New IP Limit ", Value: "", Placeholder: "2", Numeric: true}}
			m.fFocus = 0
			m.notice = ""
			m.view = viewForm
			return m, nil

		case pickChangeQuota:
			m.fMode = formChangeQuotaGB
			m.fTargetUsr = target
			m.fBack = viewProtoMenu
			m.fTitle = fmt.Sprintf("EDIT QUOTA — %s", target)
			m.fFields = []formField{{Label: "New Quota GB ", Value: "", Placeholder: "100", Numeric: true}}
			m.fFocus = 0
			m.notice = ""
			m.view = viewForm
			return m, nil

		case pickLock:
			proto := m.proto
			return m, m.startAsync("Locking "+target+"...", viewProtoMenu, func() opResultMsg {
				var err error
				if proto == accounts.ProtoSSH {
					err = accounts.LockSSHAccount(target)
				} else {
					err = accounts.LockXrayAccount(proto, target)
				}
				if err != nil {
					return opResultMsg{notice: "Lock failed: " + err.Error(), isErr: true}
				}
				return opResultMsg{notice: "Locked " + target}
			})

		case pickUnlock:
			proto := m.proto
			return m, m.startAsync("Unlocking "+target+"...", viewProtoMenu, func() opResultMsg {
				var err error
				if proto == accounts.ProtoSSH {
					err = accounts.UnlockSSHAccount(target)
				} else {
					err = accounts.UnlockXrayAccount(proto, target)
				}
				if err != nil {
					return opResultMsg{notice: "Unlock failed: " + err.Error(), isErr: true}
				}
				return opResultMsg{notice: "Unlocked " + target}
			})

		case pickDelete:
			proto := m.proto
			pUpper := strings.ToUpper(string(proto))
			m.view = viewConfirm
			m.cTitle = "DELETE ACCOUNT"
			m.cPrompt = fmt.Sprintf("Delete %s account %q?", pUpper, target)
			m.cBack = viewPickUser
			m.cRun = func(mm *Model) tea.Cmd {
				return mm.startAsync("Deleting "+target+"...", viewProtoMenu, func() opResultMsg {
					var err error
					if proto == accounts.ProtoSSH {
						err = accounts.DeleteSSHAccount(target)
					} else {
						err = accounts.DeleteXrayAccount(proto, target)
					}
					if err != nil {
						return opResultMsg{notice: "Delete failed: " + err.Error(), isErr: true}
					}
					return opResultMsg{notice: "Deleted " + target}
				})
			}
			return m, nil
		}
	default:
		if len(msg.Runes) > 0 {
			changed := false
			for _, r := range msg.Runes {
				if r >= 32 && r <= 126 {
					m.pQuery += string(r)
					changed = true
				}
			}
			if changed {
				m.cursor = 0
				m.pOffset = 0
			}
		}
	}
	return m, nil
}

func (m *Model) View() string {
	var b strings.Builder

	w := m.panelW()
	b.WriteString(m.mainLine() + "\n")
	b.WriteString(bannerStyle.Width(w).Render("ZE-VPN PANEL") + "\n")
	b.WriteString(m.mainLine() + "\n")

	if m.view == viewLoading {
		b.WriteString("\n  " + titleStyle.Render(m.loadLabel) + "\n\n")
		b.WriteString("  " + renderLoadingBar(m.loadFrame, 12) + "\n\n")
		b.WriteString(m.mainLine() + "\n")
		b.WriteString(mutedStyle.Render("  Please wait...") + "\n")
		return b.String()
	}

	if m.view == viewConfirm {
		b.WriteString("\n  " + titleStyle.Render(m.cTitle) + "\n")
		b.WriteString(m.thinLine() + "\n")
		b.WriteString("  " + warnStyle.Render(m.cPrompt) + "\n\n")
		b.WriteString(m.mainLine() + "\n")
		b.WriteString("  " + errStyle.Render("[y] Confirm") + mutedStyle.Render("  •  [n / Esc] Cancel") + "\n")
		return b.String()
	}

	if m.view == viewReport {
		b.WriteString("\n  " + titleStyle.Render(m.rTitle) + "\n")
		b.WriteString(m.thinLine() + "\n")
		var rendered []string
		if m.rIsXray {
			rendered = m.buildXrayTableLines(w)
		} else {
			rendered = make([]string, len(m.rLines))
			for i, ln := range m.rLines {
				rendered[i] = styleTUILine(ln, w)
			}
		}
		total := len(rendered)
		vis := m.reportVisibleRows()
		if m.rOffset > total-vis {
			m.rOffset = total - vis
		}
		if m.rOffset < 0 {
			m.rOffset = 0
		}
		end := m.rOffset + vis
		if end > total {
			end = total
		}
		if m.rOffset > 0 {
			b.WriteString(mutedStyle.Render(fmt.Sprintf("  ▲ %d more above", m.rOffset)) + "\n")
		}
		for i := m.rOffset; i < end; i++ {
			b.WriteString("  " + rendered[i] + "\n")
		}
		if end < total {
			b.WriteString(mutedStyle.Render(fmt.Sprintf("  ▼ %d more below", total-end)) + "\n")
		}
		b.WriteString(m.mainLine() + "\n")
		startNum := 0
		if total > 0 {
			startNum = m.rOffset + 1
		}
		if m.rIsXray {
			dLabel := "d Detail"
			if m.rDetail {
				dLabel = "d Compact"
			}
			b.WriteString(mutedStyle.Render(fmt.Sprintf("  %d-%d of %d  •  ↑/↓ Scroll  •  %s  •  r Refresh  •  Esc Back", startNum, end, total, dLabel)) + "\n")
		} else if m.rRefresh != nil {
			b.WriteString(mutedStyle.Render(fmt.Sprintf("  %d-%d of %d  •  ↑/↓ Scroll  •  r Refresh  •  Esc Back", startNum, end, total)) + "\n")
		} else {
			b.WriteString(mutedStyle.Render(fmt.Sprintf("  %d-%d of %d  •  ↑/↓ Scroll  •  Esc Back", startNum, end, total)) + "\n")
		}
		return b.String()
	}

	if m.view == viewDashboard {
		b.WriteString(m.renderDashboard())
		return b.String()
	}

	if m.view == viewForm {
		b.WriteString("\n  " + titleStyle.Render(m.fTitle) + "\n")
		b.WriteString(m.thinLine() + "\n")
		sep := mutedStyle.Render(":")
		for i, f := range m.fFields {
			cursorMark := "  "
			var valDisplay string
			if i == m.fFocus {
				cursorMark = accStyle.Render("▸ ")
				if f.Value == "" && f.Placeholder != "" {
					valDisplay = accStyle.Render("█") + mutedStyle.Render(" "+f.Placeholder)
				} else {
					valDisplay = accStyle.Render(f.Value + "█")
				}
			} else if f.Value == "" && f.Placeholder != "" {
				valDisplay = mutedStyle.Render(f.Placeholder)
			} else {
				valDisplay = valStyle.Render(f.Value)
			}
			b.WriteString(fmt.Sprintf("%s%s %s %s\n", cursorMark, labelStyle.Render(f.Label), sep, valDisplay))
		}
		if m.notice != "" {
			b.WriteString("\n  " + m.notice + "\n")
		}
		b.WriteString(m.mainLine() + "\n")
		b.WriteString(mutedStyle.Render("  Tab Next  •  Enter Save  •  Esc/Ctrl+C Back") + "\n")
		return b.String()
	}

	if m.view == viewPickUser {
		actLabel := "SELECT ACCOUNT"
		switch m.pAction {
		case pickDetail:
			actLabel = "ACCOUNT CONFIG — " + strings.ToUpper(string(m.proto))
		case pickRenew:
			actLabel = "RENEW ACCOUNT — " + strings.ToUpper(string(m.proto))
		case pickDelete:
			actLabel = "DELETE ACCOUNT — " + strings.ToUpper(string(m.proto))
		case pickChangeIP:
			actLabel = "EDIT IP LIMIT — " + strings.ToUpper(string(m.proto))
		case pickChangeQuota:
			actLabel = "EDIT QUOTA — " + strings.ToUpper(string(m.proto))
		case pickLock:
			actLabel = "LOCK ACCOUNT — " + strings.ToUpper(string(m.proto))
		case pickUnlock:
			actLabel = "UNLOCK ACCOUNT — " + strings.ToUpper(string(m.proto))
		}

		filtered := m.filteredPickerUsers()
		total := len(filtered)
		vis := m.pickerVisibleRows()
		m.syncPickerViewport(total)

		b.WriteString("\n  " + titleStyle.Render(actLabel) + "\n")
		if m.pQuery != "" {
			b.WriteString(fmt.Sprintf("  %s %s\n", labelStyle.Render("Search:"), accStyle.Render(m.pQuery+"█")))
		} else {
			b.WriteString(mutedStyle.Render("  Type to search or use arrows") + "\n")
		}
		b.WriteString(m.thinLine() + "\n")
		if total == 0 {
			b.WriteString(warnStyle.Render("  No matching accounts") + "\n")
		} else {
			end := m.pOffset + vis
			if end > total {
				end = total
			}
			if m.pOffset > 0 {
				b.WriteString(mutedStyle.Render(fmt.Sprintf("  ▲ %d more above", m.pOffset)) + "\n")
			}
			for i := m.pOffset; i < end; i++ {
				a := filtered[i]
				row := fmt.Sprintf(" %2d. %-18s  %s", i+1, a.Username, a.Expired)
				if i == m.cursor {
					b.WriteString(renderShimmerBox("▸"+row, w, m.shimmerFrame) + "\n")
				} else {
					b.WriteString(textStyle.Render(" "+row) + "\n")
				}
			}
			if end < total {
				b.WriteString(mutedStyle.Render(fmt.Sprintf("  ▼ %d more below", total-end)) + "\n")
			}
			b.WriteString(m.mainLine() + "\n")
			b.WriteString(mutedStyle.Render(fmt.Sprintf("  %d-%d of %d  •  Enter Select  •  Esc Back", m.pOffset+1, end, total)) + "\n")
		}
		return b.String()
	}

	if m.view == viewSlowDNS {
		b.WriteString("\n  " + titleStyle.Render("SLOWDNS") + "\n")
		b.WriteString(m.thinLine() + "\n")
		sdnsState := errStyle.Render("OFF")
		for _, sv := range m.snap.Services {
			if sv.Name == "slowdns" && sv.Active {
				sdnsState = okStyle.Render("ON")
				break
			}
		}
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("Status     "), sdnsState))
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("Domain     "), accStyle.Render(m.snap.Domain)))
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("Nameserver "), accStyle.Render(m.snap.SlowDNSNS)))
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("Public Key "), warnStyle.Render(m.snap.SlowDNSPub)))
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("UDP Port   "), textStyle.Render("53")))
		b.WriteString(m.mainLine() + "\n")
	} else if m.view == viewProtoMenu {
		pTitle := strings.ToUpper(string(m.proto))
		b.WriteString(fmt.Sprintf("\n  %s  %s\n", titleStyle.Render(pTitle), mutedStyle.Render(fmt.Sprintf("%d accounts", len(m.currentAccounts())))))
		b.WriteString(m.thinLine() + "\n")
	} else if m.view == viewBackup {
		b.WriteString("\n  " + titleStyle.Render("TELEGRAM BACKUP") + "\n")
		b.WriteString(m.thinLine() + "\n")
		tok, cid := sysops.ReadBotConfig()
		botState := errStyle.Render("Not Configured")
		if tok != "" && cid != "" {
			botState = okStyle.Render("Configured")
		}
		abState := mutedStyle.Render("Inactive")
		if sysops.AutoBackupStatus() == "Active" {
			abState = okStyle.Render("Active")
		}
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("Telegram Bot"), botState))
		b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("Auto Backup "), abState))
		b.WriteString(m.thinLine() + "\n")
	} else if m.view == viewSystem {
		b.WriteString("\n  " + titleStyle.Render("SYSTEM") + "\n")
		b.WriteString(m.thinLine() + "\n")
	} else if m.view == viewServices {
		b.WriteString("\n  " + titleStyle.Render("SERVICES") + "\n")
		b.WriteString(m.thinLine() + "\n")
	} else if m.view == viewAutoReboot {
		b.WriteString("\n  " + titleStyle.Render("AUTO REBOOT") + "\n")
		b.WriteString(m.thinLine() + "\n")
	} else if m.view == viewAutokill {
		b.WriteString("\n  " + titleStyle.Render("SSH AUTOKILL") + "\n")
		b.WriteString(m.thinLine() + "\n")
	}

	if m.notice != "" {
		b.WriteString("  " + m.notice + "\n")
	}

	items := m.itemsForCurrentView()
	for i, it := range items {
		if i == m.cursor {
			b.WriteString(renderShimmerBox(fmt.Sprintf(" ▸ %s  %s", it.Key, it.Label), w, m.shimmerFrame) + "\n")
		} else {
			b.WriteString(fmt.Sprintf("   %s  %s\n", warnStyle.Render(it.Key), textStyle.Render(it.Label)))
		}
	}
	b.WriteString(m.mainLine() + "\n")
	b.WriteString(mutedStyle.Render("  0-9/↑↓ Select  •  Enter Open  •  Esc Back") + "\n")
	return b.String()
}

func (m *Model) renderDashboard() string {
	var b strings.Builder

	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("OS     "), textStyle.Render(m.snap.OSName)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s  %s\n", labelStyle.Render("RAM    "), textStyle.Render(fmt.Sprintf("%dM/%dM", m.snap.MemUsedMB, m.snap.MemTotalMB)), renderMiniBar(m.snap.MemPercent, 8)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s  %s\n", labelStyle.Render("DISK   "), textStyle.Render(fmt.Sprintf("%.1fG/%.1fG", m.snap.DiskUsedGB, m.snap.DiskTotalGB)), renderMiniBar(m.snap.DiskPercent, 8)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("CITY   "), textStyle.Render(m.snap.City)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("ISP    "), textStyle.Render(m.snap.ISP)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("IP     "), accStyle.Render(m.snap.IP)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("DOMAIN "), accStyle.Render(m.snap.Domain)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("UPTIME "), textStyle.Render(m.snap.Uptime)))
	b.WriteString(m.thinLine() + "\n")
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %-13s %s\n", labelStyle.Render("MONTH  "), textStyle.Render(m.snap.BW.MonthTotal), mutedStyle.Render(m.snap.BW.MonthName)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("RX     "), textStyle.Render(m.snap.BW.MonthRX)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("TX     "), textStyle.Render(m.snap.BW.MonthTX)))
	b.WriteString(m.thinLine() + "\n")
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %-13s %s\n", labelStyle.Render("DAY    "), textStyle.Render(m.snap.BW.DayTotal), mutedStyle.Render(m.snap.BW.DayName)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("RX     "), textStyle.Render(m.snap.BW.DayRX)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("TX     "), textStyle.Render(m.snap.BW.DayTX)))
	b.WriteString(fmt.Sprintf("  %s "+mutedStyle.Render(":")+" %s\n", labelStyle.Render("RATE   "), textStyle.Render(m.snap.BW.TrafficRate)))
	b.WriteString(m.mainLine() + "\n")

	svcBadge := func(name string) string {
		for _, s := range m.snap.Services {
			if s.Name == name {
				if s.Active {
					return okStyle.Render("ON")
				}
				return errStyle.Render("OFF")
			}
		}
		return errStyle.Render("OFF")
	}
	b.WriteString(fmt.Sprintf("  %s %s   %s %s   %s %s   %s %s\n",
		labelStyle.Render("XRAY"), svcBadge("xray"),
		labelStyle.Render("WS"), svcBadge("ws"),
		labelStyle.Render("HAPROXY"), svcBadge("haproxy"),
		labelStyle.Render("DNS"), svcBadge("slowdns"),
	))
	b.WriteString(m.mainLine() + "\n")

	w := m.panelW()
	sep := mutedStyle.Render(":")
	b.WriteString(lipgloss.NewStyle().Width(w).Align(lipgloss.Center).Foreground(colorLabel).Render("ACCOUNTS") + "\n")
	b.WriteString(m.thinLine() + "\n")
	b.WriteString(fmt.Sprintf("  %s %s %-5s     %s %s %s\n",
		labelStyle.Render("SSH   "), sep, warnStyle.Render(fmt.Sprintf("%-4d", len(m.snap.SSHAccounts))),
		labelStyle.Render("VMESS "), sep, warnStyle.Render(fmt.Sprintf("%-4d", len(m.snap.VMessAccs)))))
	b.WriteString(fmt.Sprintf("  %s %s %-5s     %s %s %s\n",
		labelStyle.Render("VLESS "), sep, warnStyle.Render(fmt.Sprintf("%-4d", len(m.snap.VLESSAccs))),
		labelStyle.Render("TROJAN"), sep, warnStyle.Render(fmt.Sprintf("%-4d", len(m.snap.TrojanAccs)))))
	b.WriteString(m.mainLine() + "\n")

	if m.notice != "" {
		b.WriteString("  " + m.notice + "\n")
	}

	items := m.itemsForCurrentView()
	half := (len(items) + 1) / 2
	cellW := (w - 6) / 2
	if cellW < 19 {
		cellW = 19
	}
	for i := 0; i < half; i++ {
		left := renderMenuCell(items[i], i == m.cursor, cellW, m.shimmerFrame)
		right := ""
		if i+half < len(items) {
			right = renderMenuCell(items[i+half], i+half == m.cursor, cellW, m.shimmerFrame)
		}
		b.WriteString("  " + left + "  " + right + "\n")
	}
	b.WriteString(m.mainLine() + "\n")
	b.WriteString(mutedStyle.Render("  ↑/↓ Select  •  Enter Open  •  r Refresh  •  q Quit") + "\n")
	return b.String()
}

var (
	// Visible dim slate box (#26303D) with continuous soft metallic sheen wave (#4B637E crest)
	shimmerBgHex = []string{"#4B637E", "#425870", "#394C61", "#314153", "#2B3848", "#26303D"}
	shimmerFgHex = []string{"#FFFFFF", "#F1F5F9", "#E2E8F0", "#CBD5E1", "#B6C2CF", "#A3B1C2"}
)

func renderShimmerBox(text string, width, frame int) string {
	runes := []rune(text)
	if len(runes) > width && width > 1 {
		runes = append(runes[:width-1], '…')
	}
	for len(runes) < width {
		runes = append(runes, ' ')
	}
	// Smooth continuous back-and-forth wave without dead pauses
	maxPos := len(runes) - 1
	if maxPos < 1 {
		maxPos = 1
	}
	cycle := maxPos * 2
	step := frame % cycle
	crest := step
	if step > maxPos {
		crest = cycle - step
	}
	var b strings.Builder
	for i, r := range runes {
		dist := i - crest
		if dist < 0 {
			dist = -dist
		}
		idx := dist
		if idx >= len(shimmerBgHex) {
			idx = len(shimmerBgHex) - 1
		}
		st := lipgloss.NewStyle().
			Bold(idx <= 2).
			Foreground(lipgloss.Color(shimmerFgHex[idx])).
			Background(lipgloss.Color(shimmerBgHex[idx]))
		b.WriteString(st.Render(string(r)))
	}
	return b.String()
}

func renderMenuCell(it menuItem, selected bool, width, frame int) string {
	if selected {
		return renderShimmerBox(fmt.Sprintf("▸ %s  %s", it.Key, it.Label), width, frame)
	}
	plain := fmt.Sprintf("  %s  %s", it.Key, it.Label)
	pad := width - len(plain)
	if pad < 0 {
		pad = 0
	}
	return fmt.Sprintf("  %s  %s%s", warnStyle.Render(it.Key), textStyle.Render(it.Label), strings.Repeat(" ", pad))
}
