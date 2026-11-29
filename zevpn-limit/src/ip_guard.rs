use crate::telegram::TelegramNotifier;
use std::collections::{HashMap, HashSet};
use std::fs::{self, File};
use std::io::{Read, Seek, SeekFrom};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::path::Path;
use std::process::Command;
use std::time::{Duration, Instant};

const XRAY_REJECT_LOG: &str = "/var/log/xray/ip-reject.log";
const SSH_IP_LIMIT_DIR: &str = "/etc/kyt/limit/ssh/ip";
const WS_PEERS_DIR: &str = "/run/ws-peers";
const ALERT_COOLDOWN: Duration = Duration::from_secs(600);
const HEARTBEAT_INTERVAL: Duration = Duration::from_secs(60);
const MAX_REJECT_LOG_BYTES: u64 = 1024 * 1024;
const INITIAL_AUTH_TAIL_BYTES: u64 = 256 * 1024;
const SSH_REQUIRED_STRIKES: u8 = 2;

pub struct IpGuardState {
    reject_log_offset: u64,
    auth_log_offset: u64,
    auth_initialized: bool,
    use_journald: bool,
    journal_seeded: bool,
    blind_cycles: u8,
    last_heartbeat: Instant,
    last_alert: HashMap<String, Instant>,
    pid_cache: HashMap<u32, (String, String)>,
    ssh_strikes: HashMap<String, u8>,
}

impl IpGuardState {
    pub fn new() -> Self {
        let initial_offset = fs::metadata(XRAY_REJECT_LOG).map(|m| m.len()).unwrap_or(0);
        Self {
            reject_log_offset: initial_offset,
            auth_log_offset: 0,
            auth_initialized: false,
            use_journald: false,
            journal_seeded: false,
            blind_cycles: 0,
            last_heartbeat: Instant::now(),
            last_alert: HashMap::new(),
            pid_cache: HashMap::new(),
            ssh_strikes: HashMap::new(),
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

    fn read_auth_file_delta(&mut self) -> Option<String> {
        let log_path = if Path::new("/var/log/auth.log").exists() {
            "/var/log/auth.log"
        } else if Path::new("/var/log/secure").exists() {
            "/var/log/secure"
        } else {
            return None;
        };

        let meta = fs::metadata(log_path).ok()?;
        let len = meta.len();

        if !self.auth_initialized {
            self.auth_initialized = true;
            self.auth_log_offset = len.saturating_sub(INITIAL_AUTH_TAIL_BYTES);
        } else if len < self.auth_log_offset {
            self.auth_log_offset = 0;
        }

        if len == self.auth_log_offset {
            return Some(String::new());
        }

        let mut f = File::open(log_path).ok()?;
        f.seek(SeekFrom::Start(self.auth_log_offset)).ok()?;
        let mut raw = Vec::new();
        f.read_to_end(&mut raw).ok()?;
        self.auth_log_offset = len;
        Some(String::from_utf8_lossy(&raw).into_owned())
    }

    fn read_journald_delta(&mut self) -> String {
        let since = if self.journal_seeded {
            "-2 min"
        } else {
            "-12 hours"
        };
        let mut args = vec!["-u", "dropbear", "--no-pager", "--since", since];
        if !self.journal_seeded {
            // journalctl applies -n from the START of --since, so use -r to read
            // the newest entries first. This one-time seed covers sessions that
            // logged in before auth.log migration (including old -EF children).
            args.push("-r");
        }
        if let Ok(res) = Command::new("journalctl").args(&args).output() {
            if res.status.success() {
                self.journal_seeded = true;
                return String::from_utf8_lossy(&res.stdout).into_owned();
            }
        }
        String::new()
    }

    fn collect_dropbear_log_delta(&mut self, live_count: usize) -> String {
        let mut out = String::new();
        if let Some(file_delta) = self.read_auth_file_delta() {
            if file_delta.contains("dropbear[") {
                self.use_journald = false;
            }
            out.push_str(&file_delta);
        } else {
            self.use_journald = true;
        }

        if self.use_journald {
            out.push_str(&self.read_journald_delta());
        } else if !self.journal_seeded && live_count > 1 {
            // One-time seed to catch sessions that logged in before auth.log migration.
            // This does not switch the primary source to journald.
            out.push_str(&self.read_journald_delta());
        }
        out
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
            let (mut proto, mut user, mut ip, mut id_key, mut limit, mut active) =
                ("", "", "", "", "", "");
            for tok in line.split_whitespace() {
                if let Some(v) = tok.strip_prefix("proto=") {
                    proto = v;
                } else if let Some(v) = tok.strip_prefix("user=") {
                    user = v;
                } else if let Some(v) = tok.strip_prefix("ip=") {
                    ip = v;
                } else if let Some(v) = tok.strip_prefix("id=") {
                    id_key = v;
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
                "[INFO] xray multi-ip blocked proto={proto} user={user} ip={ip} id={id_key} limit={limit} active={active}"
            );
            if !dry_run {
                let p_up = proto.to_ascii_uppercase();
                let blocked_disp = if id_key.is_empty() {
                    ip.to_string()
                } else {
                    format!("{ip} ({id_key})")
                };
                let html = format!(
                    "<b>MULTI-IP BLOCKED ({p_up})</b>\n\
                     <code>User    : {user}\n\
                     Limit   : {limit} IP\n\
                     Blocked : {blocked_disp}\n\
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
            self.ssh_strikes.clear();
            return;
        }

        self.pid_cache.retain(|pid, _| live_pids.contains_key(pid));

        let delta = self.collect_dropbear_log_delta(live_pids.len());
        if !delta.is_empty() {
            for line in delta.lines() {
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

        if live_pids.len() > 1 && self.pid_cache.is_empty() {
            self.blind_cycles = self.blind_cycles.saturating_add(1);
            if self.blind_cycles == 2 {
                eprintln!(
                    "[WARN] ssh tracking blind: live={} tracked=0; enabling journald fallback",
                    live_pids.len()
                );
                self.use_journald = true;
                self.journal_seeded = false;
            }
        } else {
            self.blind_cycles = 0;
        }

        let mut by_user: HashMap<String, HashMap<String, HashMap<String, Vec<(u32, u64)>>>> =
            HashMap::new();
        for (&pid, (user, raw_ip)) in &self.pid_cache {
            let start = *live_pids.get(&pid).unwrap_or(&0);
            let id_key = ip_to_identity_key(raw_ip);
            by_user
                .entry(user.clone())
                .or_default()
                .entry(id_key)
                .or_default()
                .entry(raw_ip.clone())
                .or_default()
                .push((pid, start));
        }

        let active_users: HashSet<String> = by_user.keys().cloned().collect();
        self.ssh_strikes.retain(|u, _| active_users.contains(u));

        let mut over_limit_count = 0usize;

        for (user, id_map) in by_user {
            let limit = read_ssh_ip_limit(&user);
            if limit == 0 {
                self.ssh_strikes.remove(&user);
                continue;
            }
            let max_raw_per_prefix = (limit.saturating_mul(3)).max(4);

            let mut kill_pids: Vec<u32> = Vec::new();
            let mut blocked_labels: Vec<String> = Vec::new();
            let mut kept_labels: Vec<String> = Vec::new();

            if id_map.len() > limit {
                let mut id_entries: Vec<(String, u64, Vec<u32>)> = id_map
                    .into_iter()
                    .map(|(id_key, raw_map)| {
                        let mut min_start = u64::MAX;
                        let mut pids = Vec::new();
                        for list in raw_map.into_values() {
                            for (p, s) in list {
                                if s < min_start {
                                    min_start = s;
                                }
                                pids.push(p);
                            }
                        }
                        (id_key, min_start, pids)
                    })
                    .collect();
                id_entries.sort_by_key(|(_, start, _)| *start);

                for (id_key, _, _) in &id_entries[..limit] {
                    kept_labels.push(id_key.clone());
                }
                for (id_key, _, pids) in &id_entries[limit..] {
                    blocked_labels.push(id_key.clone());
                    kill_pids.extend(pids.iter().copied());
                }
            } else {
                for (id_key, raw_map) in id_map {
                    if raw_map.len() <= max_raw_per_prefix {
                        continue;
                    }
                    let mut raw_entries: Vec<(String, u64, Vec<u32>)> = raw_map
                        .into_iter()
                        .map(|(ip, pids)| {
                            let min_start = pids.iter().map(|(_, s)| *s).min().unwrap_or(u64::MAX);
                            let p_list: Vec<u32> = pids.into_iter().map(|(p, _)| p).collect();
                            (ip, min_start, p_list)
                        })
                        .collect();
                    raw_entries.sort_by_key(|(_, start, _)| *start);
                    for (ip, _, _) in &raw_entries[..max_raw_per_prefix] {
                        kept_labels.push(ip.clone());
                    }
                    for (ip, _, pids) in &raw_entries[max_raw_per_prefix..] {
                        blocked_labels.push(format!("{ip} ({id_key})"));
                        kill_pids.extend(pids.iter().copied());
                    }
                }
            }

            if kill_pids.is_empty() {
                self.ssh_strikes.remove(&user);
                continue;
            }
            over_limit_count += 1;

            let strikes = self.ssh_strikes.entry(user.clone()).or_insert(0);
            *strikes = strikes.saturating_add(1);
            if *strikes < SSH_REQUIRED_STRIKES {
                continue;
            }
            *strikes = 0;

            eprintln!(
                "[INFO] ssh multi-ip enforce user={user} limit={limit} kept={kept_labels:?} blocked={blocked_labels:?} pids={kill_pids:?}"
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
                        blocked_labels.join(", "),
                        kept_labels.join(", ")
                    );
                    notifier.send_html(&html).await;
                }
            }
        }

        if self.last_heartbeat.elapsed() >= HEARTBEAT_INTERVAL {
            self.last_heartbeat = Instant::now();
            let src = if self.use_journald { "journald" } else { "auth.log" };
            eprintln!(
                "[INFO] ssh heartbeat live={} tracked={} over_limit={} source={}",
                live_pids.len(),
                self.pid_cache.len(),
                over_limit_count,
                src
            );
        }
    }
}

fn ip_to_identity_key(ip_str: &str) -> String {
    match ip_str.parse::<IpAddr>() {
        Ok(IpAddr::V4(v4)) => {
            let masked = u32::from(v4) & 0xFFFF_F000;
            format!("{}/20", Ipv4Addr::from(masked))
        }
        Ok(IpAddr::V6(v6)) => {
            let mut seg = v6.octets();
            for b in seg.iter_mut().skip(7) {
                *b = 0;
            }
            format!("{}/56", Ipv6Addr::from(seg))
        }
        Err(_) => ip_str.to_string(),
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
