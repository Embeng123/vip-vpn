use crate::telegram::TelegramNotifier;
use std::collections::{HashMap, HashSet};
use std::fs::{self, File};
use std::io::{Read, Seek, SeekFrom};
use std::path::Path;
use std::process::Command;
use std::time::{Duration, Instant};

const XRAY_REJECT_LOG: &str = "/var/log/xray/ip-reject.log";
const SSH_IP_LIMIT_DIR: &str = "/etc/kyt/limit/ssh/ip";
const WS_PEERS_DIR: &str = "/run/ws-peers";
const ALERT_COOLDOWN: Duration = Duration::from_secs(600);
const MAX_REJECT_LOG_BYTES: u64 = 1024 * 1024;

pub struct IpGuardState {
    reject_log_offset: u64,
    last_alert: HashMap<String, Instant>,
    pid_cache: HashMap<u32, (String, String)>,
}

impl IpGuardState {
    pub fn new() -> Self {
        let initial_offset = fs::metadata(XRAY_REJECT_LOG).map(|m| m.len()).unwrap_or(0);
        Self {
            reject_log_offset: initial_offset,
            last_alert: HashMap::new(),
            pid_cache: HashMap::new(),
        }
    }

    pub async fn run_cycle(&mut self, notifier: &TelegramNotifier, dry_run: bool) {
        self.poll_xray_rejections(notifier, dry_run).await;
        self.enforce_ssh_multi_ip(notifier, dry_run).await;
    }

    fn should_alert(&mut self, key: &str) -> bool {
        let now = Instant::now();
        if let Some(&prev) = self.last_alert.get(key) {
            if now.duration_since(prev) < ALERT_COOLDOWN {
                return false;
            }
        }
        if self.last_alert.len() > 1024 {
            self.last_alert
                .retain(|_, &mut ts| now.duration_since(ts) < ALERT_COOLDOWN);
        }
        self.last_alert.insert(key.to_string(), now);
        true
    }

    async fn poll_xray_rejections(&mut self, notifier: &TelegramNotifier, dry_run: bool) {
        let Ok(meta) = fs::metadata(XRAY_REJECT_LOG) else {
            self.reject_log_offset = 0;
            return;
        };
        let len = meta.len();
        if len < self.reject_log_offset {
            self.reject_log_offset = 0;
        }
        if len == self.reject_log_offset {
            return;
        }

        let Ok(mut f) = File::open(XRAY_REJECT_LOG) else {
            return;
        };
        if f.seek(SeekFrom::Start(self.reject_log_offset)).is_err() {
            return;
        }
        let mut buf = String::new();
        if f.read_to_string(&mut buf).is_err() {
            return;
        }
        self.reject_log_offset = len;

        if len > MAX_REJECT_LOG_BYTES && !dry_run {
            let _ = fs::write(XRAY_REJECT_LOG, "");
            self.reject_log_offset = 0;
        }

        for line in buf.lines() {
            let (mut proto, mut user, mut ip, mut limit, mut active) = ("", "", "", "", "");
            for tok in line.split_whitespace() {
                if let Some(v) = tok.strip_prefix("proto=") {
                    proto = v;
                } else if let Some(v) = tok.strip_prefix("user=") {
                    user = v;
                } else if let Some(v) = tok.strip_prefix("ip=") {
                    ip = v;
                } else if let Some(v) = tok.strip_prefix("limit=") {
                    limit = v;
                } else if let Some(v) = tok.strip_prefix("active=") {
                    active = v;
                }
            }
            if user.is_empty() || ip.is_empty() {
                continue;
            }
            let alert_key = format!("xray:{proto}:{user}");
            if !self.should_alert(&alert_key) {
                continue;
            }
            eprintln!(
                "[INFO] xray multi-ip blocked proto={proto} user={user} blocked_ip={ip} limit={limit} active={active}"
            );
            if !dry_run {
                let p_up = proto.to_ascii_uppercase();
                let html = format!(
                    "<b>MULTI-IP BLOCKED ({p_up})</b>\n\
                     <code>User    : {user}\n\
                     Limit   : {limit} IP\n\
                     Blocked : {ip}\n\
                     Active  : {active}</code>"
                );
                notifier.send_html(&html).await;
            }
        }
    }

    async fn enforce_ssh_multi_ip(&mut self, notifier: &TelegramNotifier, dry_run: bool) {
        let live_pids = live_dropbear_pids();
        if live_pids.is_empty() {
            self.pid_cache.clear();
            return;
        }

        self.pid_cache.retain(|pid, _| live_pids.contains_key(pid));

        let has_unmapped = live_pids.keys().any(|pid| !self.pid_cache.contains_key(pid));
        if has_unmapped {
            let log_text = read_dropbear_logs();
            for line in log_text.lines() {
                if !line.contains("Password auth succeeded for '") {
                    continue;
                }
                let Some(pid) = parse_dropbear_pid(line) else {
                    continue;
                };
                if !live_pids.contains_key(&pid) || self.pid_cache.contains_key(&pid) {
                    continue;
                }
                let Some((user, raw_ip)) = parse_dropbear_user_ip(line) else {
                    continue;
                };
                if let Some(real_ip) = resolve_ws_peer_ip(&raw_ip) {
                    self.pid_cache.insert(pid, (user, real_ip));
                }
            }
        }

        let mut by_user: HashMap<String, HashMap<String, Vec<(u32, u64)>>> = HashMap::new();
        for (&pid, (user, ip)) in &self.pid_cache {
            let start = *live_pids.get(&pid).unwrap_or(&0);
            by_user
                .entry(user.clone())
                .or_default()
                .entry(ip.clone())
                .or_default()
                .push((pid, start));
        }

        for (user, ip_map) in by_user {
            let limit = read_ssh_ip_limit(&user);
            if limit == 0 || ip_map.len() <= limit {
                continue;
            }

            let mut ip_entries: Vec<(String, u64, Vec<u32>)> = ip_map
                .into_iter()
                .map(|(ip, pids)| {
                    let min_start = pids.iter().map(|(_, s)| *s).min().unwrap_or(u64::MAX);
                    let pid_list: Vec<u32> = pids.into_iter().map(|(p, _)| p).collect();
                    (ip, min_start, pid_list)
                })
                .collect();
            ip_entries.sort_by_key(|(_, start, _)| *start);

            let kept_ips: Vec<String> = ip_entries[..limit]
                .iter()
                .map(|(ip, _, _)| ip.clone())
                .collect();
            let mut blocked_ips: Vec<String> = Vec::new();
            let mut kill_pids: Vec<u32> = Vec::new();
            for (ip, _, pids) in &ip_entries[limit..] {
                blocked_ips.push(ip.clone());
                kill_pids.extend(pids.iter().copied());
            }

            eprintln!(
                "[INFO] ssh multi-ip enforce user={user} limit={limit} kept={kept_ips:?} killing_ips={blocked_ips:?} pids={kill_pids:?}"
            );
            if !dry_run {
                for pid in &kill_pids {
                    let _ = Command::new("kill").args(["-TERM", &pid.to_string()]).status();
                    self.pid_cache.remove(pid);
                }
                let alert_key = format!("ssh:{user}");
                if self.should_alert(&alert_key) {
                    let html = format!(
                        "<b>MULTI-IP BLOCKED (SSH)</b>\n\
                         <code>User    : {user}\n\
                         Limit   : {limit} IP\n\
                         Blocked : {}\n\
                         Active  : {}</code>",
                        blocked_ips.join(", "),
                        kept_ips.join(", ")
                    );
                    notifier.send_html(&html).await;
                }
            }
        }
    }
}

fn read_ssh_ip_limit(user: &str) -> usize {
    let p = Path::new(SSH_IP_LIMIT_DIR).join(user);
    fs::read_to_string(p)
        .ok()
        .and_then(|s| s.trim().parse::<usize>().ok())
        .unwrap_or(0)
}

fn is_loopback(ip: &str) -> bool {
    ip == "127.0.0.1" || ip == "::1" || ip.starts_with("127.")
}

fn resolve_ws_peer_ip(raw_ip: &str) -> Option<String> {
    let s = raw_ip.trim();
    if let Some(port) = s
        .strip_prefix("127.0.0.1:")
        .or_else(|| s.strip_prefix("[::1]:"))
    {
        let peer_file = Path::new(WS_PEERS_DIR).join(port);
        let real = fs::read_to_string(peer_file).ok()?;
        let trimmed = real.trim();
        if trimmed.is_empty() || is_loopback(trimmed) {
            return None;
        }
        return Some(trimmed.to_string());
    }
    let ip = if let Some((host, _)) = s.rsplit_once(':') {
        if !host.contains(':') || (host.starts_with('[') && host.ends_with(']')) {
            host.trim_matches(&['[', ']'][..])
        } else {
            s
        }
    } else {
        s
    };
    if ip.is_empty() || is_loopback(ip) {
        return None;
    }
    Some(ip.to_string())
}

fn live_dropbear_pids() -> HashMap<u32, u64> {
    let mut map = HashMap::new();
    let Ok(entries) = fs::read_dir("/proc") else {
        return map;
    };
    let mut seen: HashSet<u32> = HashSet::new();
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(name_str) = name.to_str() else {
            continue;
        };
        let Ok(pid) = name_str.parse::<u32>() else {
            continue;
        };
        let Ok(comm) = fs::read_to_string(entry.path().join("comm")) else {
            continue;
        };
        if comm.trim() != "dropbear" {
            continue;
        }
        let start_ticks = fs::read_to_string(entry.path().join("stat"))
            .ok()
            .and_then(|s| {
                let after = s.rsplit_once(')')?.1;
                after.split_whitespace().nth(19)?.parse::<u64>().ok()
            })
            .unwrap_or(0);
        if seen.insert(pid) {
            map.insert(pid, start_ticks);
        }
    }
    map
}

fn read_dropbear_logs() -> String {
    let mut out = String::new();
    for path in ["/var/log/auth.log", "/var/log/secure"] {
        if let Ok(s) = fs::read_to_string(path) {
            out.push_str(&s);
            out.push('\n');
        }
    }
    if let Ok(res) = Command::new("journalctl")
        .args(["-u", "dropbear", "--no-pager", "-n", "2000"])
        .output()
    {
        if res.status.success() {
            out.push_str(&String::from_utf8_lossy(&res.stdout));
        }
    }
    out
}

fn parse_dropbear_pid(line: &str) -> Option<u32> {
    let idx = line.find("dropbear[")?;
    let rest = &line[idx + "dropbear[".len()..];
    let end = rest.find(']')?;
    rest[..end].parse::<u32>().ok()
}

fn parse_dropbear_user_ip(line: &str) -> Option<(String, String)> {
    let u_start =
        line.find("Password auth succeeded for '")? + "Password auth succeeded for '".len();
    let u_rest = &line[u_start..];
    let u_end = u_rest.find('\'')?;
    let user = u_rest[..u_end].to_string();

    let from_idx = u_rest[u_end..].find(" from ")?;
    let ip_part = u_rest[u_end + from_idx + " from ".len()..]
        .split_whitespace()
        .next()?;
    Some((user, ip_part.to_string()))
}
