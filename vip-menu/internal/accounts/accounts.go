package accounts

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	XrayConfigPath = "/etc/xray/config.json"
	XrayAccessLog  = "/var/log/xray/access.log"
	SSHDBPath      = "/etc/ssh/.ssh.db"
	BotDBPath      = "/etc/bot/.bot.db"
)

type Protocol string

const (
	ProtoSSH    Protocol = "ssh"
	ProtoVMess  Protocol = "vmess"
	ProtoVLESS  Protocol = "vless"
	ProtoTrojan Protocol = "trojan"
)

var validUserRe = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)
var validUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func ValidateCustomUUID(p Protocol, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if p == ProtoTrojan {
		if strings.ContainsAny(s, " \t\r\n\"\\") {
			return "", fmt.Errorf("password/UUID cannot contain spaces or quotes")
		}
		return s, nil
	}
	s = strings.ToLower(s)
	if !validUUIDRe.MatchString(s) {
		return "", fmt.Errorf("invalid UUID (use xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx)")
	}
	return s, nil
}


func UUIDExistsError(p Protocol, raw string) error {
	val, err := ValidateCustomUUID(p, raw)
	if err != nil || val == "" {
		return err
	}
	idNeedle := fmt.Sprintf(`"id":"%s"`, val)
	passNeedle := fmt.Sprintf(`"password":"%s"`, val)
	if b, err := os.ReadFile(XrayConfigPath); err == nil {
		text := strings.ToLower(string(b))
		if p == ProtoTrojan {
			if strings.Contains(string(b), passNeedle) {
				return fmt.Errorf("password/UUID already exists in trojan")
			}
		} else if strings.Contains(text, strings.ToLower(idNeedle)) || strings.Contains(string(b), passNeedle) {
			return fmt.Errorf("UUID %q already exists", val)
		}
	}
	for _, xp := range []Protocol{ProtoVMess, ProtoVLESS, ProtoTrojan} {
		if b, err := os.ReadFile(protoDBPath(xp)); err == nil {
			for _, ln := range strings.Split(string(b), "\n") {
				f := strings.Fields(ln)
				if len(f) >= 4 && strings.EqualFold(f[3], val) {
					return fmt.Errorf("UUID already exists in %s (%s)", xp, f[1])
				}
			}
		}
	}
	return nil
}

func NormalizeUsername(u string) string {
	return strings.ToLower(strings.TrimSpace(u))
}


func UsernameExistsError(p Protocol, rawUser string) error {
	u := NormalizeUsername(rawUser)
	if u == "" {
		return nil
	}
	if p == ProtoSSH {
		if b, err := os.ReadFile("/etc/passwd"); err == nil {
			prefix := u + ":"
			for _, ln := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(ln, prefix) {
					return fmt.Errorf("username %q already exists in ssh", u)
				}
			}
		}
		if b, err := os.ReadFile(SSHDBPath); err == nil {
			for _, ln := range strings.Split(string(b), "\n") {
				f := strings.Fields(ln)
				if len(f) >= 2 && f[0] == "#ssh#" && f[1] == u {
					return fmt.Errorf("username %q already exists in ssh", u)
				}
			}
		}
		return nil
	}

	if raw, err := os.ReadFile(XrayConfigPath); err == nil {
		for _, ln := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(ln)
			var foundProto string
			switch {
			case strings.HasPrefix(trimmed, "### "):
				foundProto = "vmess"
			case strings.HasPrefix(trimmed, "#& "):
				foundProto = "vless"
			case strings.HasPrefix(trimmed, "#! "):
				foundProto = "trojan"
			default:
				continue
			}
			f := strings.Fields(trimmed)
			if len(f) >= 2 && f[1] == u {
				return fmt.Errorf("username %q already exists in %s", u, foundProto)
			}
		}
	}
	for _, xp := range []Protocol{ProtoVMess, ProtoVLESS, ProtoTrojan} {
		for _, locked := range ListLockedXrayUsers(xp) {
			if locked == u {
				return fmt.Errorf("username %q already exists (locked in %s)", u, xp)
			}
		}
	}
	return nil
}

func ValidateUsername(u string) error {
	if !validUserRe.MatchString(u) {
		return fmt.Errorf("username must be letters and numbers only")
	}
	return nil
}

// NewUUIDv4 generates a standard RFC 4122 UUIDv4 using crypto/rand (0 external deps).
func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func RandomTrialUser(prefix string) string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	num := (int(b[0])<<8 | int(b[1])) % 9000 + 1000
	return fmt.Sprintf("%s%d", prefix, num)
}

func RandomPassword(length int) string {
	if length < 2 {
		length = 6
	}
	const letters = "abcdefghijklmnopqrstuvwxyz"
	const digits = "0123456789"
	const all = letters + digits

	buf := make([]byte, length)
	rnd := make([]byte, length+4)
	_, _ = rand.Read(rnd)

	buf[0] = letters[int(rnd[0])%len(letters)]
	buf[1] = digits[int(rnd[1])%len(digits)]
	for i := 2; i < length; i++ {
		buf[i] = all[int(rnd[i])%len(all)]
	}
	// Fisher-Yates shuffle using remaining random bytes
	for i := length - 1; i > 0; i-- {
		j := int(rnd[i%len(rnd)]^rnd[(i+2)%len(rnd)]) % (i + 1)
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

func RandomPasswordRange(minLen, maxLen int) string {
	if minLen < 2 {
		minLen = 6
	}
	if maxLen < minLen {
		maxLen = minLen
	}
	var b [1]byte
	_, _ = rand.Read(b[:])
	length := minLen + int(b[0])%(maxLen-minLen+1)
	return RandomPassword(length)
}

func ParseTrialDuration(raw string) (time.Duration, string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, "", fmt.Errorf("duration is required (example: 30m or 1h)")
	}
	dur, err := time.ParseDuration(s)
	if err != nil || dur < time.Minute {
		return 0, "", fmt.Errorf("invalid duration %q (use e.g. 1m, 30m, 1h)", raw)
	}
	if dur%(time.Minute) != 0 {
		return 0, "", fmt.Errorf("use minutes or hours only (e.g. 15m, 1h)")
	}
	return dur, s, nil
}

func ScheduleTrialDeletion(p Protocol, user string, dur time.Duration) error {
	secs := int(dur.Seconds())
	if secs < 60 {
		secs = 60
	}
	bin := "/usr/local/bin/vip-menu"
	if _, err := os.Stat(bin); err != nil {
		if exe, e := os.Executable(); e == nil {
			bin = exe
		}
	}
	unit := fmt.Sprintf("vip-trial-del-%s-%s-%d", p, user, time.Now().Unix())
	cmd := exec.Command("systemd-run",
		fmt.Sprintf("--on-active=%ds", secs),
		"--unit="+unit,
		"--description=Auto-delete trial "+string(p)+" "+user,
		bin, "--delete-account", string(p), user,
	)
	if err := cmd.Run(); err == nil {
		return nil
	}
	// Fallback if systemd-run is unavailable
	bg := fmt.Sprintf("nohup sh -c 'sleep %d && %s --delete-account %s %s' >/dev/null 2>&1 &", secs, bin, p, user)
	return exec.Command("sh", "-c", bg).Run()
}

func protoMarker(p Protocol) string {
	switch p {
	case ProtoVMess:
		return "###"
	case ProtoVLESS:
		return "#&"
	case ProtoTrojan:
		return "#!"
	default:
		return ""
	}
}

func protoInboundMarkers(p Protocol) []string {
	switch p {
	case ProtoVMess:
		return []string{"#vmess", "#vmessgrpc", "#vmesshu", "#vmessxhttp"}
	case ProtoVLESS:
		return []string{"#vless", "#vlessgrpc", "#vlesshu", "#vlessxhttp"}
	case ProtoTrojan:
		return []string{"#trojanws", "#trojangrpc", "#trojanhu", "#trojanxhttp"}
	default:
		return nil
	}
}

func protoDBPath(p Protocol) string {
	switch p {
	case ProtoVMess:
		return "/etc/vmess/.vmess.db"
	case ProtoVLESS:
		return "/etc/vless/.vless.db"
	case ProtoTrojan:
		return "/etc/trojan/.trojan.db"
	default:
		return SSHDBPath
	}
}

func protoQuotaDir(p Protocol) string {
	return "/etc/" + string(p)
}

func protoIPLimitDir(p Protocol) string {
	return "/etc/kyt/limit/" + string(p) + "/ip"
}

func readTrimmed(path, fallback string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return fallback
	}
	return v
}

func writeAtomic(path string, content []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, content, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func reloadXray() {
	if err := exec.Command("systemctl", "reload", "xray").Run(); err != nil {
		_ = exec.Command("systemctl", "restart", "xray").Run()
	}
}

func sendTelegram(htmlText string) {
	b, err := os.ReadFile(BotDBPath)
	if err != nil {
		return
	}
	var chatID, key string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "#bot# ") {
			f := strings.Fields(line)
			if len(f) >= 3 {
				key = f[1]
				chatID = f[2]
				break
			}
		}
	}
	if chatID == "" || key == "" {
		return
	}
	client := &http.Client{Timeout: 8 * time.Second}
	form := url.Values{}
	form.Set("chat_id", chatID)
	form.Set("disable_web_page_preview", "1")
	form.Set("parse_mode", "html")
	form.Set("text", htmlText)
	resp, err := client.PostForm("https://api.telegram.org/bot"+key+"/sendMessage", form)
	if err == nil {
		_ = resp.Body.Close()
	}
}

// ---------- Xray (VMess / VLESS / Trojan) CRUD ----------

type XrayCreateParams struct {
	Proto    Protocol
	Username string
	UUID     string
	Days     int
	QuotaGB  int
	IPLimit  int
}

type XrayLinks struct {
	WSTLS     string
	WSNTLS    string
	GRPC      string
	HUTLS     string
	HUNTLS    string
	XHTTPTLS  string
	XHTTPNTLS string
	TxtURL    string
}

func BuildXrayLinks(p Protocol, domain, user, uuid string) XrayLinks {
	switch p {
	case ProtoVLESS:
		return XrayLinks{
			WSTLS:     fmt.Sprintf("vless://%s@%s:443?path=%%2Fvless&security=tls&encryption=none&host=%s&type=ws&sni=%s#%s", uuid, domain, domain, domain, user),
			WSNTLS:    fmt.Sprintf("vless://%s@%s:80?path=%%2Fvless&security=none&encryption=none&host=%s&type=ws#%s", uuid, domain, domain, user),
			GRPC:      fmt.Sprintf("vless://%s@%s:443?mode=gun&security=tls&encryption=none&host=%s&type=grpc&serviceName=vless-grpc&sni=%s#%s", uuid, domain, domain, domain, user),
			HUTLS:     fmt.Sprintf("vless://%s@%s:443?path=%%2Fupvless&security=tls&encryption=none&host=%s&type=httpupgrade&sni=%s#%s-HU-TLS", uuid, domain, domain, domain, user),
			HUNTLS:    fmt.Sprintf("vless://%s@%s:80?path=%%2Fupvless&security=none&encryption=none&host=%s&type=httpupgrade#%s-HU-NTLS", uuid, domain, domain, user),
			XHTTPTLS:  fmt.Sprintf("vless://%s@%s:443?path=%%2Fvless-xhttp&mode=auto&security=tls&encryption=none&host=%s&type=xhttp&sni=%s#%s-XHTTP-TLS", uuid, domain, domain, domain, user),
			XHTTPNTLS: fmt.Sprintf("vless://%s@%s:80?path=%%2Fvless-xhttp&mode=auto&security=none&encryption=none&host=%s&type=xhttp#%s-XHTTP-NTLS", uuid, domain, domain, user),
			TxtURL:    fmt.Sprintf("https://%s:81/vless-%s.txt", domain, user),
		}
	case ProtoTrojan:
		return XrayLinks{
			WSTLS:     fmt.Sprintf("trojan://%s@%s:443?path=%%2Ftrojan-ws&security=tls&host=%s&type=ws&sni=%s#%s", uuid, domain, domain, domain, user),
			WSNTLS:    fmt.Sprintf("trojan://%s@%s:80?path=%%2Ftrojan-ws&security=none&host=%s&type=ws#%s", uuid, domain, domain, user),
			GRPC:      fmt.Sprintf("trojan://%s@%s:443?mode=gun&security=tls&type=grpc&serviceName=trojan-grpc&sni=%s#%s", uuid, domain, domain, user),
			HUTLS:     fmt.Sprintf("trojan://%s@%s:443?path=%%2Fuptrojan&security=tls&host=%s&type=httpupgrade&sni=%s#%s-HU-TLS", uuid, domain, domain, domain, user),
			HUNTLS:    fmt.Sprintf("trojan://%s@%s:80?path=%%2Fuptrojan&security=none&host=%s&type=httpupgrade#%s-HU-NTLS", uuid, domain, domain, user),
			XHTTPTLS:  fmt.Sprintf("trojan://%s@%s:443?path=%%2Ftrojan-xhttp&mode=auto&security=tls&host=%s&type=xhttp&sni=%s#%s-XHTTP-TLS", uuid, domain, domain, domain, user),
			XHTTPNTLS: fmt.Sprintf("trojan://%s@%s:80?path=%%2Ftrojan-xhttp&mode=auto&security=none&host=%s&type=xhttp#%s-XHTTP-NTLS", uuid, domain, domain, user),
			TxtURL:    fmt.Sprintf("https://%s:81/trojan-%s.txt", domain, user),
		}
	default: // VMess
		mk := func(ps, port, net, typ, path, tls string) string {
			obj := map[string]string{
				"v":    "2",
				"ps":   ps,
				"add":  domain,
				"port": port,
				"id":   uuid,
				"aid":  "0",
				"net":  net,
				"path": path,
				"type": typ,
				"host": domain,
				"tls":  tls,
				"sni":  domain,
			}
			if tls == "none" {
				obj["sni"] = ""
			}
			raw, _ := json.Marshal(obj)
			return "vmess://" + base64.StdEncoding.EncodeToString(raw)
		}
		return XrayLinks{
			WSTLS:     mk(user, "443", "ws", "none", "/vmess", "tls"),
			WSNTLS:    mk(user, "80", "ws", "none", "/vmess", "none"),
			GRPC:      mk(user, "443", "grpc", "gun", "vmess-grpc", "tls"),
			HUTLS:     mk(user+"-HU-TLS", "443", "httpupgrade", "none", "/upvmess", "tls"),
			HUNTLS:    mk(user+"-HU-NTLS", "80", "httpupgrade", "none", "/upvmess", "none"),
			XHTTPTLS:  mk(user+"-XHTTP-TLS", "443", "xhttp", "auto", "/vmess-xhttp", "tls"),
			XHTTPNTLS: mk(user+"-XHTTP-NTLS", "80", "xhttp", "auto", "/vmess-xhttp", "none"),
			TxtURL:    fmt.Sprintf("https://%s:81/vmess-%s.txt", domain, user),
		}
	}
}

func AddXrayAccountToFile(configPath string, params XrayCreateParams) (uuid, exp string, err error) {
	params.Username = NormalizeUsername(params.Username)
	if err := ValidateUsername(params.Username); err != nil {
		return "", "", err
	}
	if params.Days <= 0 {
		params.Days = 1
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return "", "", fmt.Errorf("failed to read %s: %w", configPath, err)
	}
	content := string(raw)
	marker := protoMarker(params.Proto)

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		var foundProto string
		switch {
		case strings.HasPrefix(trimmed, "### "):
			foundProto = "vmess"
		case strings.HasPrefix(trimmed, "#& "):
			foundProto = "vless"
		case strings.HasPrefix(trimmed, "#! "):
			foundProto = "trojan"
		default:
			continue
		}
		f := strings.Fields(trimmed)
		if len(f) >= 2 && f[1] == params.Username {
			return "", "", fmt.Errorf("username %q already exists in %s", params.Username, foundProto)
		}
	}

	if strings.TrimSpace(params.UUID) != "" {
		uuid, err = ValidateCustomUUID(params.Proto, params.UUID)
		if err != nil {
			return "", "", err
		}
		if strings.Contains(strings.ToLower(content), fmt.Sprintf(`"id":"%s"`, strings.ToLower(uuid))) ||
			strings.Contains(content, fmt.Sprintf(`"password":"%s"`, uuid)) {
			return "", "", fmt.Errorf("UUID %q already exists", uuid)
		}
	} else {
		uuid, err = NewUUIDv4()
		if err != nil {
			return "", "", err
		}
	}
	exp = time.Now().AddDate(0, 0, params.Days).Format("2006-01-02")

	var clientLine string
	switch params.Proto {
	case ProtoVMess:
		clientLine = fmt.Sprintf(`},{"id": "%s","alterId": 0,"email": "%s"`, uuid, params.Username)
	case ProtoVLESS:
		clientLine = fmt.Sprintf(`},{"id": "%s","email": "%s"`, uuid, params.Username)
	case ProtoTrojan:
		clientLine = fmt.Sprintf(`},{"password": "%s","email": "%s"`, uuid, params.Username)
	default:
		return "", "", fmt.Errorf("unsupported protocol: %s", params.Proto)
	}

	block := fmt.Sprintf("%s %s %s\n%s", marker, params.Username, exp, clientLine)
	inserted := 0
	for _, mk := range protoInboundMarkers(params.Proto) {
		target := mk + "\n"
		if strings.Contains(content, target) {
			content = strings.Replace(content, target, mk+"\n"+block+"\n", 1)
			inserted++
		}
	}
	if inserted == 0 {
		return "", "", fmt.Errorf("inbound marker %s not found in %s", params.Proto, configPath)
	}

	// Validate config using xray -t if /usr/local/bin/xray exists and editing real config
	if configPath == XrayConfigPath {
		tmpCheck := fmt.Sprintf("/tmp/xray-check-%d.json", time.Now().UnixNano())
		if err := os.WriteFile(tmpCheck, []byte(content), 0644); err != nil {
			return "", "", err
		}
		defer os.Remove(tmpCheck)
		if _, statErr := os.Stat("/usr/local/bin/xray"); statErr == nil {
			if out, verr := exec.Command("/usr/local/bin/xray", "-t", "-config", tmpCheck).CombinedOutput(); verr != nil {
				return "", "", fmt.Errorf("xray config validation failed: %s", strings.TrimSpace(string(out)))
			}
		}
	}

	if err := writeAtomic(configPath, []byte(content), 0644); err != nil {
		return "", "", err
	}
	return uuid, exp, nil
}

func CreateXrayAccount(params XrayCreateParams) (string, error) {
	params.Username = NormalizeUsername(params.Username)
	if err := UsernameExistsError(params.Proto, params.Username); err != nil {
		return "", err
	}
	uuid, exp, err := AddXrayAccountToFile(XrayConfigPath, params)
	if err != nil {
		return "", err
	}

	// Save IP limit, quota, and .db
	if params.IPLimit > 0 {
		_ = writeAtomic(filepath.Join(protoIPLimitDir(params.Proto), params.Username), []byte(fmt.Sprintf("%d\n", params.IPLimit)), 0644)
	}
	if params.QuotaGB > 0 {
		bytesVal := int64(params.QuotaGB) * 1024 * 1024 * 1024
		_ = writeAtomic(filepath.Join(protoQuotaDir(params.Proto), params.Username), []byte(fmt.Sprintf("%d\n", bytesVal)), 0644)
	}
	_ = upsertDBLine(protoDBPath(params.Proto), params.Username, fmt.Sprintf("### %s %s %s %d %d", params.Username, exp, uuid, params.QuotaGB, params.IPLimit))

	reloadXray()

	domain := readTrimmed("/etc/xray/domain", "localhost")
	links := BuildXrayLinks(params.Proto, domain, params.Username, uuid)
	detail := FormatXrayDetail(params.Proto, domain, params.Username, uuid, exp, params.QuotaGB, params.IPLimit, links)
	_ = writeAtomic(fmt.Sprintf("/var/www/html/%s-%s.txt", params.Proto, params.Username), []byte(detail), 0644)
	sendTelegram(fmt.Sprintf("<b>Create %s Success</b>\n<code>User : %s\nExp  : %s\nHost : %s</code>\n\n<code>%s</code>", strings.ToUpper(string(params.Proto)), params.Username, exp, domain, links.WSTLS))
	return detail, nil
}

func CreateXrayTrialAccount(p Protocol, dur time.Duration, durLabel string, ipLimit, quotaGB int) (string, error) {
	user := RandomTrialUser("trial")
	params := XrayCreateParams{
		Proto:    p,
		Username: user,
		Days:     1,
		QuotaGB:  quotaGB,
		IPLimit:  ipLimit,
	}
	uuid, _, err := AddXrayAccountToFile(XrayConfigPath, params)
	if err != nil {
		return "", err
	}

	expTime := time.Now().Add(dur)
	expLabel := fmt.Sprintf("%s (%s)", expTime.Format("2006-01-02 15:04"), durLabel)

	if ipLimit > 0 {
		_ = writeAtomic(filepath.Join(protoIPLimitDir(p), user), []byte(fmt.Sprintf("%d\n", ipLimit)), 0644)
	}
	if quotaGB > 0 {
		bytesVal := int64(quotaGB) * 1024 * 1024 * 1024
		_ = writeAtomic(filepath.Join(protoQuotaDir(p), user), []byte(fmt.Sprintf("%d\n", bytesVal)), 0644)
	}
	_ = upsertDBLine(protoDBPath(p), user, fmt.Sprintf("### %s %s %s %d %d", user, expTime.Format("2006-01-02"), uuid, quotaGB, ipLimit))

	reloadXray()
	_ = ScheduleTrialDeletion(p, user, dur)

	domain := readTrimmed("/etc/xray/domain", "localhost")
	links := BuildXrayLinks(p, domain, user, uuid)
	detail := FormatXrayDetail(p, domain, user, uuid, expLabel, quotaGB, ipLimit, links)
	_ = writeAtomic(fmt.Sprintf("/var/www/html/%s-%s.txt", p, user), []byte(detail), 0644)
	sendTelegram(fmt.Sprintf("<b>Trial %s Created</b>\n<code>User : %s\nExp  : %s\nHost : %s</code>\n\n<code>%s</code>", strings.ToUpper(string(p)), user, expLabel, domain, links.WSTLS))
	return detail, nil
}

func FormatXrayDetail(p Protocol, domain, user, uuid, exp string, quotaGB, ipLimit int, l XrayLinks) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Remarks  : %s\n", user)
	fmt.Fprintf(&b, "Domain   : %s\n", domain)
	fmt.Fprintf(&b, "User ID  : %s\n", uuid)
	fmt.Fprintf(&b, "Expired  : %s\n", exp)
	fmt.Fprintf(&b, "IP Limit : %d  |  Quota : %d GB\n", ipLimit, quotaGB)
	fmt.Fprintf(&b, "────────────────────────────────────────────────────\n")
	fmt.Fprintf(&b, "WS TLS :\n%s\n\n", l.WSTLS)
	fmt.Fprintf(&b, "WS Non-TLS :\n%s\n\n", l.WSNTLS)
	fmt.Fprintf(&b, "HTTPUpgrade TLS :\n%s\n\n", l.HUTLS)
	fmt.Fprintf(&b, "HTTPUpgrade Non-TLS :\n%s\n\n", l.HUNTLS)
	fmt.Fprintf(&b, "XHTTP TLS :\n%s\n\n", l.XHTTPTLS)
	fmt.Fprintf(&b, "XHTTP Non-TLS :\n%s\n\n", l.XHTTPNTLS)
	fmt.Fprintf(&b, "gRPC TLS :\n%s\n", l.GRPC)
	fmt.Fprintf(&b, "────────────────────────────────────────────────────\n")
	fmt.Fprintf(&b, "Config File : %s\n", l.TxtURL)
	return b.String()
}

func GetXrayAccountDetail(p Protocol, user string) (string, error) {
	domain := readTrimmed("/etc/xray/domain", "localhost")
	uuid, exp, quotaGB, ipLimit := lookupXrayDB(p, user)
	if uuid == "" {
		uuid, exp = lookupXrayFromConfig(XrayConfigPath, p, user)
	}
	if uuid == "" {
		return "", fmt.Errorf("account %q not found", user)
	}
	links := BuildXrayLinks(p, domain, user, uuid)
	return FormatXrayDetail(p, domain, user, uuid, exp, quotaGB, ipLimit, links), nil
}

func lookupXrayDB(p Protocol, user string) (uuid, exp string, quotaGB, ipLimit int) {
	b, err := os.ReadFile(protoDBPath(p))
	if err != nil {
		return "", "", 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && f[0] == "###" && f[1] == user {
			exp = f[2]
			uuid = f[3]
			if len(f) >= 5 {
				quotaGB, _ = strconv.Atoi(f[4])
			}
			if len(f) >= 6 {
				ipLimit, _ = strconv.Atoi(f[5])
			}
			return
		}
	}
	return "", "", 0, 0
}

func lookupXrayFromConfig(configPath string, p Protocol, user string) (uuid, exp string) {
	b, err := os.ReadFile(configPath)
	if err != nil {
		return "", ""
	}
	marker := protoMarker(p)
	lines := strings.Split(string(b), "\n")
	for i := 0; i+1 < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, marker+" ") {
			f := strings.Fields(trimmed)
			if len(f) >= 2 && f[1] == user {
				if len(f) >= 3 {
					exp = f[2]
				}
				re := regexp.MustCompile(`"(?:id|password)"\s*:\s*"([^"]+)"`)
				if m := re.FindStringSubmatch(lines[i+1]); len(m) == 2 {
					return m[1], exp
				}
			}
		}
	}
	return "", ""
}

func DeleteXrayAccountFromFile(configPath string, p Protocol, user string) (bool, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return false, err
	}
	marker := protoMarker(p)
	var out []string
	skipping := false
	removed := false

	for _, line := range strings.Split(string(raw), "\n") {
		if !skipping {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, marker+" ") {
				f := strings.Fields(trimmed)
				if len(f) >= 2 && f[1] == user {
					skipping = true
					removed = true
					continue
				}
			}
			out = append(out, line)
		} else if strings.HasPrefix(strings.TrimSpace(line), "},{") {
			skipping = false
		}
	}
	if !removed {
		return false, nil
	}
	if err := writeAtomic(configPath, []byte(strings.Join(out, "\n")), 0644); err != nil {
		return false, err
	}
	return true, nil
}

func DeleteXrayAccount(p Protocol, user string) error {
	removed, err := DeleteXrayAccountFromFile(XrayConfigPath, p, user)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("account %q not found", user)
	}
	_ = removeDBLine(protoDBPath(p), user)
	_ = os.Remove(filepath.Join(protoQuotaDir(p), user))
	_ = os.Remove(filepath.Join(protoIPLimitDir(p), user))
	_ = os.Remove(fmt.Sprintf("/var/www/html/%s-%s.txt", p, user))
	reloadXray()
	return nil
}

func RenewXrayAccountInFile(configPath string, p Protocol, user string, addDays int) (string, error) {
	if addDays <= 0 {
		return "", fmt.Errorf("days must be greater than 0")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return "", err
	}
	marker := protoMarker(p)
	lines := strings.Split(string(raw), "\n")
	newExp := ""
	updated := false

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, marker+" ") {
			f := strings.Fields(trimmed)
			if len(f) >= 3 && f[1] == user {
				if newExp == "" {
					baseTime := time.Now()
					if parsed, perr := time.Parse("2006-01-02", f[2]); perr == nil && parsed.After(baseTime) {
						baseTime = parsed
					}
					newExp = baseTime.AddDate(0, 0, addDays).Format("2006-01-02")
				}
				lines[i] = fmt.Sprintf("%s %s %s", marker, user, newExp)
				updated = true
			}
		}
	}
	if !updated {
		return "", fmt.Errorf("account %q not found", user)
	}
	if err := writeAtomic(configPath, []byte(strings.Join(lines, "\n")), 0644); err != nil {
		return "", err
	}
	return newExp, nil
}

func RenewXrayAccount(p Protocol, user string, addDays int) (string, error) {
	newExp, err := RenewXrayAccountInFile(XrayConfigPath, p, user, addDays)
	if err != nil {
		return "", err
	}
	uuid, _, quotaGB, ipLimit := lookupXrayDB(p, user)
	if uuid != "" {
		_ = upsertDBLine(protoDBPath(p), user, fmt.Sprintf("### %s %s %s %d %d", user, newExp, uuid, quotaGB, ipLimit))
	}
	reloadXray()
	return newExp, nil
}

// ---------- SSH CRUD ----------

type SSHCreateParams struct {
	Username string
	Password string
	Days     int
	IPLimit  int
}

func CreateSSHAccount(params SSHCreateParams) (string, error) {
	params.Username = NormalizeUsername(params.Username)
	if err := ValidateUsername(params.Username); err != nil {
		return "", err
	}
	params.Password = strings.TrimSpace(params.Password)
	if params.Password == "" {
		params.Password = RandomPasswordRange(6, 10)
	}
	if params.Days <= 0 {
		params.Days = 1
	}

	expDate := time.Now().AddDate(0, 0, params.Days)
	expISO := expDate.Format("2006-01-02")
	expHuman := expDate.Format("02 Jan, 2006")

	if out, err := exec.Command("useradd", "-e", expISO, "-s", "/bin/false", "-M", params.Username).CombinedOutput(); err != nil {
		return "", fmt.Errorf("useradd failed: %s", strings.TrimSpace(string(out)))
	}
	chp := exec.Command("chpasswd")
	chp.Stdin = strings.NewReader(params.Username + ":" + params.Password + "\n")
	if out, err := chp.CombinedOutput(); err != nil {
		return "", fmt.Errorf("chpasswd failed: %s", strings.TrimSpace(string(out)))
	}

	if params.IPLimit > 0 {
		_ = writeAtomic(filepath.Join(protoIPLimitDir(ProtoSSH), params.Username), []byte(fmt.Sprintf("%d\n", params.IPLimit)), 0644)
	}
	_ = upsertDBLine(SSHDBPath, params.Username, fmt.Sprintf("#ssh# %s %s 0 %d %s", params.Username, params.Password, params.IPLimit, expHuman))

	detail := FormatSSHDetail(params.Username, params.Password, params.IPLimit, expHuman)
	_ = writeAtomic(fmt.Sprintf("/var/www/html/ssh-%s.txt", params.Username), []byte(detail), 0644)
	domain := readTrimmed("/etc/xray/domain", "-")
	ns := readTrimmed("/etc/xray/dns", "Not set")
	pub := readFirstNonEmpty([]string{"/etc/slowdns/server.pub", "/root/slowdns/server.pub"}, "Not set")
	sendTelegram(fmt.Sprintf("<b>Create SSH Success</b>\n<code>Host : %s\nUser : %s\nPass : %s\nExp  : %s\nNS   : %s\nPub  : %s</code>", domain, params.Username, params.Password, expHuman, ns, pub))
	return detail, nil
}

func CreateSSHTrialAccount(dur time.Duration, durLabel string, ipLimit int) (string, error) {
	user := RandomTrialUser("trial")
	pass := RandomPassword(6)

	expTime := time.Now().Add(dur)
	expISO := expTime.AddDate(0, 0, 1).Format("2006-01-02")
	expLabel := fmt.Sprintf("%s (%s)", expTime.Format("2006-01-02 15:04"), durLabel)

	if out, err := exec.Command("useradd", "-e", expISO, "-s", "/bin/false", "-M", user).CombinedOutput(); err != nil {
		return "", fmt.Errorf("useradd failed: %s", strings.TrimSpace(string(out)))
	}
	chp := exec.Command("chpasswd")
	chp.Stdin = strings.NewReader(user + ":" + pass + "\n")
	if out, err := chp.CombinedOutput(); err != nil {
		return "", fmt.Errorf("chpasswd failed: %s", strings.TrimSpace(string(out)))
	}

	if ipLimit > 0 {
		_ = writeAtomic(filepath.Join(protoIPLimitDir(ProtoSSH), user), []byte(fmt.Sprintf("%d\n", ipLimit)), 0644)
	}
	_ = upsertDBLine(SSHDBPath, user, fmt.Sprintf("#ssh# %s %s 0 %d %s", user, pass, ipLimit, expLabel))
	_ = ScheduleTrialDeletion(ProtoSSH, user, dur)

	detail := FormatSSHDetail(user, pass, ipLimit, expLabel)
	_ = writeAtomic(fmt.Sprintf("/var/www/html/ssh-%s.txt", user), []byte(detail), 0644)
	domain := readTrimmed("/etc/xray/domain", "-")
	ns := readTrimmed("/etc/xray/dns", "Not set")
	pub := readFirstNonEmpty([]string{"/etc/slowdns/server.pub", "/root/slowdns/server.pub"}, "Not set")
	sendTelegram(fmt.Sprintf("<b>Trial SSH Created</b>\n<code>Host : %s\nUser : %s\nPass : %s\nExp  : %s\nNS   : %s\nPub  : %s</code>", domain, user, pass, expLabel, ns, pub))
	return detail, nil
}

func FormatSSHDetail(user, pass string, ipLimit int, expHuman string) string {
	domain := readTrimmed("/etc/xray/domain", "-")
	ip := readTrimmed("/root/.myip", "-")
	ns := readTrimmed("/etc/xray/dns", "Not set")
	pub := readFirstNonEmpty([]string{"/etc/slowdns/server.pub", "/root/slowdns/server.pub"}, "Not set")

	var b strings.Builder
	fmt.Fprintf(&b, "Host          : %s\n", domain)
	fmt.Fprintf(&b, "IP VPS        : %s\n", ip)
	fmt.Fprintf(&b, "Username      : %s\n", user)
	fmt.Fprintf(&b, "Password      : %s\n", pass)
	fmt.Fprintf(&b, "IP Limit      : %d\n", ipLimit)
	fmt.Fprintf(&b, "Expired       : %s\n", expHuman)
	fmt.Fprintf(&b, "────────────────────────────────────────────────────\n")
	fmt.Fprintf(&b, "SSH CUSTOM    : %s:80@%s:%s\n", domain, user, pass)
	fmt.Fprintf(&b, "SSH SSL/TLS   : %s:443@%s:%s\n", domain, user, pass)
	fmt.Fprintf(&b, "UDP CUSTOM    : %s:1-65535@%s:%s\n", domain, user, pass)
	fmt.Fprintf(&b, "────────────────────────────────────────────────────\n")
	fmt.Fprintf(&b, "SLOWDNS\n")
	fmt.Fprintf(&b, "Nameserver    : %s\n", ns)
	fmt.Fprintf(&b, "Public Key    : %s\n", pub)
	fmt.Fprintf(&b, "DNS Port      : 53\n")
	fmt.Fprintf(&b, "────────────────────────────────────────────────────\n")
	return b.String()
}

func GetSSHAccountDetail(user string) (string, error) {
	b, err := os.ReadFile(SSHDBPath)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "#ssh#" && f[1] == user {
			pass := f[2]
			ipLimit := 0
			exp := "-"
			if len(f) >= 5 {
				ipLimit, _ = strconv.Atoi(f[4])
			}
			if len(f) >= 6 {
				exp = strings.Join(f[5:], " ")
			}
			return FormatSSHDetail(user, pass, ipLimit, exp), nil
		}
	}
	return "", fmt.Errorf("SSH account %q not found", user)
}

func DeleteSSHAccount(user string) error {
	_ = exec.Command("pkill", "-u", user).Run()
	_ = exec.Command("userdel", "-f", user).Run()
	_ = removeDBLine(SSHDBPath, user)
	_ = os.Remove(filepath.Join(protoIPLimitDir(ProtoSSH), user))
	_ = os.Remove(fmt.Sprintf("/var/www/html/ssh-%s.txt", user))
	return nil
}

func RenewSSHAccount(user string, addDays int) (string, error) {
	if addDays <= 0 {
		return "", fmt.Errorf("days must be greater than 0")
	}
	expDate := time.Now().AddDate(0, 0, addDays)
	expISO := expDate.Format("2006-01-02")
	expHuman := expDate.Format("02 Jan, 2006")
	if out, err := exec.Command("chage", "-E", expISO, user).CombinedOutput(); err != nil {
		return "", fmt.Errorf("chage failed: %s", strings.TrimSpace(string(out)))
	}
	// Update .ssh.db if present
	b, err := os.ReadFile(SSHDBPath)
	if err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) >= 5 && f[0] == "#ssh#" && f[1] == user {
				_ = upsertDBLine(SSHDBPath, user, fmt.Sprintf("#ssh# %s %s %s %s %s", user, f[2], f[3], f[4], expHuman))
				break
			}
		}
	}
	return expHuman, nil
}

// ---------- Login Checks & Maintenance ----------

func IPToIdentityKey(ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return ipStr
	}
	if v4 := ip.To4(); v4 != nil {
		mask := net.CIDRMask(20, 32)
		return fmt.Sprintf("%s/20", v4.Mask(mask).String())
	}
	mask := net.CIDRMask(56, 128)
	return fmt.Sprintf("%s/56", ip.Mask(mask).String())
}

func isLoopbackIP(ip string) bool {
	return ip == "127.0.0.1" || ip == "::1" || strings.HasPrefix(ip, "127.")
}

func ResolveRealIP(ipField string) string {
	s := strings.TrimSpace(ipField)
	var port string
	if strings.HasPrefix(s, "127.0.0.1:") {
		port = strings.TrimPrefix(s, "127.0.0.1:")
	} else if strings.HasPrefix(s, "[::1]:") {
		port = strings.TrimPrefix(s, "[::1]:")
	}
	if port != "" {
		realIP := readTrimmed(filepath.Join("/run/ws-peers", port), "")
		if realIP == "" || isLoopbackIP(realIP) {
			return ""
		}
		return realIP
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.Trim(s, "[]")
	if s == "" || isLoopbackIP(s) {
		return ""
	}
	return s
}


type XrayIPGroup struct {
	Prefix string
	IPs    []string
}

type XrayUserLogin struct {
	Username string
	Limit    int
	LimitStr string
	Groups   []XrayIPGroup
	RawTotal int
}

func CollectXrayLoginsFromLog(logPath string, users []string, p Protocol) []XrayUserLogin {
	userSet := make(map[string]struct{}, len(users))
	for _, u := range users {
		userSet[u] = struct{}{}
	}
	activeByID := make(map[string]map[string]map[string]struct{})

	if f, err := os.Open(logPath); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			idx := strings.LastIndex(line, "email: ")
			if idx < 0 {
				continue
			}
			email := strings.TrimSpace(line[idx+len("email: "):])
			if _, ok := userSet[email]; !ok {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 3 {
				continue
			}
			raw := strings.TrimPrefix(strings.TrimPrefix(fields[2], "tcp:"), "udp:")
			if host, _, err := net.SplitHostPort(raw); err == nil {
				raw = host
			}
			ip := strings.Trim(raw, "[]")
			if ip == "" || isLoopbackIP(ip) {
				continue
			}
			idKey := IPToIdentityKey(ip)
			if activeByID[email] == nil {
				activeByID[email] = make(map[string]map[string]struct{})
			}
			if activeByID[email][idKey] == nil {
				activeByID[email][idKey] = make(map[string]struct{})
			}
			activeByID[email][idKey][ip] = struct{}{}
		}
	}

	names := make([]string, 0, len(activeByID))
	for u := range activeByID {
		names = append(names, u)
	}
	sort.Strings(names)

	out := make([]XrayUserLogin, 0, len(names))
	for _, u := range names {
		idKeys := make([]string, 0, len(activeByID[u]))
		for k := range activeByID[u] {
			idKeys = append(idKeys, k)
		}
		sort.Strings(idKeys)

		groups := make([]XrayIPGroup, 0, len(idKeys))
		rawTotal := 0
		for _, k := range idKeys {
			ips := make([]string, 0, len(activeByID[u][k]))
			for ip := range activeByID[u][k] {
				ips = append(ips, ip)
			}
			sort.Strings(ips)
			rawTotal += len(ips)
			groups = append(groups, XrayIPGroup{Prefix: k, IPs: ips})
		}
		limStr := readTrimmed(filepath.Join(protoIPLimitDir(p), u), "-")
		lim, _ := strconv.Atoi(limStr)
		out = append(out, XrayUserLogin{
			Username: u,
			Limit:    lim,
			LimitStr: limStr,
			Groups:   groups,
			RawTotal: rawTotal,
		})
	}
	return out
}

func CheckXrayLoginsFromLog(logPath string, users []string, p Protocol) string {
	userSet := make(map[string]struct{}, len(users))
	for _, u := range users {
		userSet[u] = struct{}{}
	}
	activeByID := make(map[string]map[string]map[string]struct{})

	if f, err := os.Open(logPath); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			idx := strings.LastIndex(line, "email: ")
			if idx < 0 {
				continue
			}
			email := strings.TrimSpace(line[idx+len("email: "):])
			if _, ok := userSet[email]; !ok {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 3 {
				continue
			}
			raw := strings.TrimPrefix(strings.TrimPrefix(fields[2], "tcp:"), "udp:")
			if host, _, err := net.SplitHostPort(raw); err == nil {
				raw = host
			}
			ip := strings.Trim(raw, "[]")
			if ip == "" || isLoopbackIP(ip) {
				continue
			}
			idKey := IPToIdentityKey(ip)
			if activeByID[email] == nil {
				activeByID[email] = make(map[string]map[string]struct{})
			}
			if activeByID[email][idKey] == nil {
				activeByID[email][idKey] = make(map[string]struct{})
			}
			activeByID[email][idKey][ip] = struct{}{}
		}
	}

	var b strings.Builder
	if len(activeByID) == 0 {
		b.WriteString("  No active sessions.\n")
		return b.String()
	}
	names := make([]string, 0, len(activeByID))
	for u := range activeByID {
		names = append(names, u)
	}
	sort.Strings(names)
	fmt.Fprintf(&b, "Active Users  : %d\n", len(names))
	b.WriteString("────────────────────────────────────────────────\n")
	for idx, u := range names {
		if idx > 0 {
			b.WriteByte('\n')
		}
		idKeys := make([]string, 0, len(activeByID[u]))
		rawTotal := 0
		for idKey, ipSet := range activeByID[u] {
			idKeys = append(idKeys, idKey)
			rawTotal += len(ipSet)
		}
		sort.Strings(idKeys)
		lim := readTrimmed(filepath.Join(protoIPLimitDir(p), u), "-")
		fmt.Fprintf(&b, "%-16s  [%d/%s ID  •  %d IP]\n", u, len(idKeys), lim, rawTotal)
		for _, idKey := range idKeys {
			ips := make([]string, 0, len(activeByID[u][idKey]))
			for ip := range activeByID[u][idKey] {
				ips = append(ips, ip)
			}
			sort.Strings(ips)
			fmt.Fprintf(&b, "  %s\n", idKey)
			for i := 0; i < len(ips); {
				if strings.Contains(ips[i], ":") {
					fmt.Fprintf(&b, "    %s\n", ips[i])
					i++
				} else if i+1 < len(ips) && !strings.Contains(ips[i+1], ":") {
					fmt.Fprintf(&b, "    %s, %s\n", ips[i], ips[i+1])
					i += 2
				} else {
					fmt.Fprintf(&b, "    %s\n", ips[i])
					i++
				}
			}
		}
	}
	return b.String()
}

type SSHLoginSession struct {
	PID      string
	Username string
	IP       string
	Service  string
}

var (
	reDropbearAuth = regexp.MustCompile(`dropbear\[(\d+)\]:.*Password auth succeeded for '([^']+)' from ([^\s]+)`)
	reSSHDAuth     = regexp.MustCompile(`sshd\[(\d+)\]:.*Accepted (?:password|publickey) for ([^\s]+) from ([^\s]+)`)
)

func LivePIDsByComm() (dropbear map[string]bool, sshd map[string]bool) {
	dropbear = make(map[string]bool)
	sshd = make(map[string]bool)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return dropbear, sshd
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid := e.Name()
		if len(pid) == 0 || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		commB, err := os.ReadFile(filepath.Join("/proc", pid, "comm"))
		if err != nil {
			continue
		}
		comm := strings.TrimSpace(string(commB))
		switch comm {
		case "dropbear":
			dropbear[pid] = true
		case "sshd":
			sshd[pid] = true
		}
	}
	return dropbear, sshd
}

// ParseSSHLoginsFromText matches currently active Dropbear & OpenSSH PIDs against auth logs.
func ParseSSHLoginsFromText(logText string, liveDB, liveSSH map[string]bool) (dbSess, sshSess []SSHLoginSession) {
	seenDB := make(map[string]bool)
	seenSSH := make(map[string]bool)

	for _, line := range strings.Split(logText, "\n") {
		if m := reDropbearAuth.FindStringSubmatch(line); len(m) == 4 {
			pid, user, ip := m[1], m[2], m[3]
			if liveDB[pid] && !seenDB[pid] {
				seenDB[pid] = true
				dbSess = append(dbSess, SSHLoginSession{PID: pid, Username: user, IP: ip, Service: "Dropbear"})
			}
			continue
		}
		if m := reSSHDAuth.FindStringSubmatch(line); len(m) == 4 {
			pid, user, ip := m[1], m[2], m[3]
			if liveSSH[pid] && !seenSSH[pid] {
				seenSSH[pid] = true
				sshSess = append(sshSess, SSHLoginSession{PID: pid, Username: user, IP: ip, Service: "OpenSSH"})
			}
		}
	}
	return dbSess, sshSess
}


func resolveWSPeerIP(ipField string) string {
	s := strings.TrimSpace(ipField)
	var port string
	if strings.HasPrefix(s, "127.0.0.1:") {
		port = strings.TrimPrefix(s, "127.0.0.1:")
	} else if strings.HasPrefix(s, "[::1]:") {
		port = strings.TrimPrefix(s, "[::1]:")
	}
	if port != "" {
		if realIP := readTrimmed(filepath.Join("/run/ws-peers", port), ""); realIP != "" {
			return realIP
		}
	}
	return ipField
}

func CheckSSHLogins() string {
	liveDB, liveSSH := LivePIDsByComm()

	var logBuf strings.Builder
	for _, p := range []string{"/var/log/auth.log", "/var/log/secure"} {
		if b, err := os.ReadFile(p); err == nil {
			logBuf.Write(b)
			logBuf.WriteByte('\n')
		}
	}
	if jOut, err := exec.Command("journalctl", "-u", "dropbear", "-u", "ssh", "-u", "sshd", "--no-pager", "-n", "4000").Output(); err == nil {
		logBuf.Write(jOut)
		logBuf.WriteByte('\n')
	}

	dbSess, sshSess := ParseSSHLoginsFromText(logBuf.String(), liveDB, liveSSH)

	var b strings.Builder
	fmt.Fprintf(&b, "DROPBEAR ACTIVE  %d\n", len(dbSess))
	b.WriteString("────────────────────────────────────────────────────\n")
	if len(dbSess) == 0 {
		b.WriteString("  No active Dropbear sessions.\n")
	} else {
		fmt.Fprintf(&b, "  %-7s %-16s %-6s %s\n", "PID", "Username", "Limit", "IP Address")
		for _, s := range dbSess {
			lim := readTrimmed(filepath.Join(protoIPLimitDir(ProtoSSH), s.Username), "-")
			fmt.Fprintf(&b, "  %-7s %-16s %-6s %s\n", s.PID, s.Username, lim, resolveWSPeerIP(s.IP))
		}
	}

	fmt.Fprintf(&b, "\nOPENSSH ACTIVE  %d\n", len(sshSess))
	b.WriteString("────────────────────────────────────────────────────\n")
	if len(sshSess) == 0 {
		b.WriteString("  No active OpenSSH sessions.\n")
	} else {
		fmt.Fprintf(&b, "  %-7s %-16s %-6s %s\n", "PID", "Username", "Limit", "IP Address")
		for _, s := range sshSess {
			lim := readTrimmed(filepath.Join(protoIPLimitDir(ProtoSSH), s.Username), "-")
			fmt.Fprintf(&b, "  %-7s %-16s %-6s %s\n", s.PID, s.Username, lim, s.IP)
		}
	}

	// OpenVPN active clients if logs exist
	var ovpnLines []string
	for _, logPath := range []string{"/etc/openvpn/server/openvpn-tcp.log", "/etc/openvpn/server/openvpn-udp.log"} {
		if raw, err := os.ReadFile(logPath); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "CLIENT_LIST,") {
					p := strings.Split(line, ",")
					if len(p) >= 8 {
						ovpnLines = append(ovpnLines, fmt.Sprintf("  %-16s %-20s %s", p[1], p[2], p[7]))
					}
				}
			}
		}
	}
	if len(ovpnLines) > 0 {
		fmt.Fprintf(&b, "\nOPENVPN ACTIVE  %d\n", len(ovpnLines))
		b.WriteString("────────────────────────────────────────────────────\n")
		b.WriteString(strings.Join(ovpnLines, "\n") + "\n")
	}

	return b.String()
}

func CleanExpiredXray() string {
	today := time.Now().Format("2006-01-02")
	var removed []string
	for _, p := range []Protocol{ProtoVMess, ProtoVLESS, ProtoTrojan} {
		raw, err := os.ReadFile(XrayConfigPath)
		if err != nil {
			continue
		}
		marker := protoMarker(p)
		seen := make(map[string]string)
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, marker+" ") {
				f := strings.Fields(trimmed)
				if len(f) >= 3 {
					seen[f[1]] = f[2]
				}
			}
		}
		for u, exp := range seen {
			if len(exp) == 10 && exp < today {
				if err := DeleteXrayAccount(p, u); err == nil {
					removed = append(removed, fmt.Sprintf("%s:%s (exp %s)", p, u, exp))
				}
			}
		}
	}
	if len(removed) == 0 {
		return "No expired Xray accounts."
	}
	return "Removed expired Xray accounts:\n- " + strings.Join(removed, "\n- ")
}

func ClearCacheAndLogs() string {
	_ = exec.Command("sync").Run()
	_ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("3\n"), 0644)
	for _, logFile := range []string{"/var/log/xray/access.log", "/var/log/xray/error.log", "/var/log/nginx/access.log"} {
		if _, err := os.Stat(logFile); err == nil {
			_ = os.Truncate(logFile, 0)
		}
	}
	return "Cache and logs cleared."
}

func upsertDBLine(path, user, newLine string) error {
	var lines []string
	if raw, err := os.ReadFile(path); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if strings.TrimSpace(l) == "" {
				continue
			}
			f := strings.Fields(l)
			if len(f) >= 2 && f[1] == user {
				continue
			}
			lines = append(lines, l)
		}
	}
	lines = append(lines, newLine)
	return writeAtomic(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

func removeDBLine(path, user string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		f := strings.Fields(l)
		if len(f) >= 2 && f[1] == user {
			continue
		}
		lines = append(lines, l)
	}
	return writeAtomic(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

func readFirstNonEmpty(paths []string, fallback string) string {
	for _, p := range paths {
		if v := readTrimmed(p, ""); v != "" {
			return v
		}
	}
	return fallback
}

// ---------- Extended Account Management (IP Limit, Quota, Lock/Unlock, Members, SSH Expiry) ----------

func ChangeIPLimit(p Protocol, user string, newLimit int) error {
	if newLimit < 0 {
		return fmt.Errorf("invalid IP limit")
	}
	if err := writeAtomic(filepath.Join(protoIPLimitDir(p), user), []byte(fmt.Sprintf("%d\n", newLimit)), 0644); err != nil {
		return err
	}
	if p == ProtoSSH {
		if raw, err := os.ReadFile(SSHDBPath); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				f := strings.Fields(line)
				if len(f) >= 6 && f[0] == "#ssh#" && f[1] == user {
					exp := strings.Join(f[5:], " ")
					_ = upsertDBLine(SSHDBPath, user, fmt.Sprintf("#ssh# %s %s %s %d %s", user, f[2], f[3], newLimit, exp))
					break
				}
			}
		}
	} else {
		uuid, exp, quotaGB, _ := lookupXrayDB(p, user)
		if uuid != "" {
			_ = upsertDBLine(protoDBPath(p), user, fmt.Sprintf("### %s %s %s %d %d", user, exp, uuid, quotaGB, newLimit))
		}
	}
	return nil
}

func ChangeQuotaGB(p Protocol, user string, newQuotaGB int) error {
	if newQuotaGB < 0 {
		return fmt.Errorf("invalid quota value")
	}
	if p == ProtoSSH {
		return fmt.Errorf("quota is only available for VMess/VLESS/Trojan")
	}
	qPath := filepath.Join(protoQuotaDir(p), user)
	if newQuotaGB == 0 {
		_ = os.Remove(qPath)
	} else {
		bytesVal := int64(newQuotaGB) * 1024 * 1024 * 1024
		if err := writeAtomic(qPath, []byte(fmt.Sprintf("%d\n", bytesVal)), 0644); err != nil {
			return err
		}
	}
	uuid, exp, _, ipLimit := lookupXrayDB(p, user)
	if uuid != "" {
		_ = upsertDBLine(protoDBPath(p), user, fmt.Sprintf("### %s %s %s %d %d", user, exp, uuid, newQuotaGB, ipLimit))
	}
	return nil
}

func LockSSHAccount(user string) error {
	if out, err := exec.Command("passwd", "-l", user).CombinedOutput(); err != nil {
		return fmt.Errorf("lock failed: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func UnlockSSHAccount(user string) error {
	if out, err := exec.Command("passwd", "-u", user).CombinedOutput(); err != nil {
		return fmt.Errorf("unlock failed: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func CleanExpiredSSH() string {
	todayDays := time.Now().Unix() / 86400
	raw, err := os.ReadFile("/etc/shadow")
	if err != nil {
		return "failed to read /etc/shadow: " + err.Error()
	}
	var removed []string
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.Split(line, ":")
		if len(parts) < 8 || parts[7] == "" {
			continue
		}
		user := parts[0]
		if user == "root" || user == "" {
			continue
		}
		expDays, err := strconv.ParseInt(parts[7], 10, 64)
		if err != nil || expDays <= 0 {
			continue
		}
		if expDays < todayDays {
			if err := DeleteSSHAccount(user); err == nil {
				removed = append(removed, user)
			}
		}
	}
	if len(removed) == 0 {
		return "No expired SSH accounts."
	}
	return "Removed expired SSH accounts:\n- " + strings.Join(removed, "\n- ")
}

func CleanAllExpired() string {
	return CleanExpiredSSH() + "\n\n" + CleanExpiredXray()
}

func lockedDir(p Protocol) string {
	return filepath.Join(protoQuotaDir(p), ".locked")
}

func ListLockedXrayUsers(p Protocol) []string {
	entries, err := os.ReadDir(lockedDir(p))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func LockXrayAccount(p Protocol, user string) error {
	uuid, exp, _, _ := lookupXrayDB(p, user)
	if uuid == "" {
		uuid, exp = lookupXrayFromConfig(XrayConfigPath, p, user)
	}
	if uuid == "" {
		return fmt.Errorf("account %q not found", user)
	}
	if exp == "" {
		exp = time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	}
	if err := writeAtomic(filepath.Join(lockedDir(p), user), []byte(fmt.Sprintf("%s %s\n", uuid, exp)), 0600); err != nil {
		return err
	}
	removed, err := DeleteXrayAccountFromFile(XrayConfigPath, p, user)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("account %q not found", user)
	}
	reloadXray()
	return nil
}

func UnlockXrayAccount(p Protocol, user string) error {
	lockFile := filepath.Join(lockedDir(p), user)
	b, err := os.ReadFile(lockFile)
	if err != nil {
		return fmt.Errorf("lock record for %q not found", user)
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return fmt.Errorf("invalid lock record for %q", user)
	}
	uuid, exp := f[0], f[1]

	raw, err := os.ReadFile(XrayConfigPath)
	if err != nil {
		return err
	}
	content := string(raw)
	marker := protoMarker(p)
	var clientLine string
	switch p {
	case ProtoVMess:
		clientLine = fmt.Sprintf(`},{"id": "%s","alterId": 0,"email": "%s"`, uuid, user)
	case ProtoVLESS:
		clientLine = fmt.Sprintf(`},{"id": "%s","email": "%s"`, uuid, user)
	case ProtoTrojan:
		clientLine = fmt.Sprintf(`},{"password": "%s","email": "%s"`, uuid, user)
	}
	block := fmt.Sprintf("%s %s %s\n%s", marker, user, exp, clientLine)
	for _, mk := range protoInboundMarkers(p) {
		target := mk + "\n"
		if strings.Contains(content, target) {
			content = strings.Replace(content, target, mk+"\n"+block+"\n", 1)
		}
	}
	tmpCheck := fmt.Sprintf("/tmp/xray-unlock-%d.json", time.Now().UnixNano())
	if err := os.WriteFile(tmpCheck, []byte(content), 0644); err != nil {
		return err
	}
	defer os.Remove(tmpCheck)
	if _, statErr := os.Stat("/usr/local/bin/xray"); statErr == nil {
		if out, verr := exec.Command("/usr/local/bin/xray", "-t", "-config", tmpCheck).CombinedOutput(); verr != nil {
			return fmt.Errorf("xray config validation failed: %s", strings.TrimSpace(string(out)))
		}
	}
	if err := writeAtomic(XrayConfigPath, []byte(content), 0644); err != nil {
		return err
	}
	_ = os.Remove(lockFile)
	reloadXray()
	return nil
}

func ListMembers(p Protocol, users []string, exps map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s MEMBERS  %d\n", strings.ToUpper(string(p)), len(users))
	b.WriteString("────────────────────────────────────────────────────\n")
	if len(users) == 0 {
		b.WriteString("No accounts found.\n")
		return b.String()
	}
	if p == ProtoSSH {
		fmt.Fprintf(&b, "%-3s %-16s %-8s %-14s\n", "No", "Username", "LimitIP", "Expired")
		b.WriteString("────────────────────────────────────────────────────\n")
		for i, u := range users {
			lim := readTrimmed(filepath.Join(protoIPLimitDir(p), u), "-")
			fmt.Fprintf(&b, "%-3d %-16s %-8s %-14s\n", i+1, u, lim, exps[u])
		}
		return b.String()
	}
	fmt.Fprintf(&b, "%-3s %-15s %-6s %-8s %-12s\n", "No", "Username", "LimIP", "Quota", "Expired")
	b.WriteString("────────────────────────────────────────────────────\n")
	for i, u := range users {
		lim := readTrimmed(filepath.Join(protoIPLimitDir(p), u), "-")
		qStr := "Unlim"
		if qb := readTrimmed(filepath.Join(protoQuotaDir(p), u), ""); qb != "" {
			if n, err := strconv.ParseInt(qb, 10, 64); err == nil && n > 0 {
				qStr = fmt.Sprintf("%dGB", n/(1024*1024*1024))
			}
		}
		fmt.Fprintf(&b, "%-3d %-15s %-6s %-8s %-12s\n", i+1, u, lim, qStr, exps[u])
	}
	if locked := ListLockedXrayUsers(p); len(locked) > 0 {
		b.WriteString("\nLocked accounts: " + strings.Join(locked, ", ") + "\n")
	}
	return b.String()
}
