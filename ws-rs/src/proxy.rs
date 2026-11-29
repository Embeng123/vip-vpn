use std::io;
use std::net::SocketAddr;
use std::path::PathBuf;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use socket2::{Domain, Protocol, SockAddr, SockRef, Socket, TcpKeepalive, Type};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadBuf};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::{watch, Semaphore};
use tokio::time::timeout;

use crate::config::{ListenRule, WsConfig};
use crate::ws_proto::{build_101_response, find_header_end, looks_like_http, parse_http_headers};

const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
const DIAL_TIMEOUT: Duration = Duration::from_secs(10);
const MAX_HTTP_HEADER_BYTES: usize = 16 * 1024;
const ACCEPT_ERROR_BACKOFF: Duration = Duration::from_millis(50);
const TCP_KEEPALIVE_IDLE: Duration = Duration::from_secs(60);
const TCP_KEEPALIVE_INTERVAL: Duration = Duration::from_secs(15);
const WS_PEERS_DIR: &str = "/run/ws-peers";

struct PeerMapGuard {
    path: Option<PathBuf>,
}

impl PeerMapGuard {
    fn register(local_port: Option<u16>, real_ip: &str) -> Self {
        let Some(port) = local_port else {
            return Self { path: None };
        };
        let ip = real_ip.trim();
        if ip.is_empty() {
            return Self { path: None };
        }
        let path = PathBuf::from(WS_PEERS_DIR).join(port.to_string());
        if std::fs::write(&path, format!("{ip}\n")).is_ok() {
            Self { path: Some(path) }
        } else {
            Self { path: None }
        }
    }
}

impl Drop for PeerMapGuard {
    fn drop(&mut self) {
        if let Some(p) = self.path.take() {
            let _ = std::fs::remove_file(p);
        }
    }
}

fn init_peers_dir() {
    let dir = PathBuf::from(WS_PEERS_DIR);
    let _ = std::fs::create_dir_all(&dir);
    if let Ok(entries) = std::fs::read_dir(&dir) {
        for e in entries.flatten() {
            let _ = std::fs::remove_file(e.path());
        }
    }
}

/// Parses an optional HAProxy PROXY protocol v1 header at the start of `buf`.
/// Returns `Some((real_ip, bytes_consumed))` if a complete `PROXY ...\r\n` line is present.
fn strip_proxy_v1(buf: &[u8]) -> Option<(Option<String>, usize)> {
    if !buf.starts_with(b"PROXY ") {
        return None;
    }
    let crlf = buf.windows(2).position(|w| w == b"\r\n")?;
    let line = std::str::from_utf8(&buf[..crlf]).ok()?;
    let parts: Vec<&str> = line.split_whitespace().collect();
    // PROXY TCP4 <src_ip> <dst_ip> <src_port> <dst_port>
    let real_ip = if parts.len() >= 3 && (parts[1] == "TCP4" || parts[1] == "TCP6") {
        Some(parts[2].to_string())
    } else {
        None
    };
    Some((real_ip, crlf + 2))
}

pub fn configure_tcp_socket(stream: &TcpStream) {
    let _ = stream.set_nodelay(true);
    let keepalive = TcpKeepalive::new()
        .with_time(TCP_KEEPALIVE_IDLE)
        .with_interval(TCP_KEEPALIVE_INTERVAL);
    let _ = SockRef::from(stream).set_tcp_keepalive(&keepalive);
}

pub fn bind_tcp_listener(addr: SocketAddr) -> io::Result<TcpListener> {
    let domain = match addr {
        SocketAddr::V4(_) => Domain::IPV4,
        SocketAddr::V6(_) => Domain::IPV6,
    };
    let sock = Socket::new(domain, Type::STREAM, Some(Protocol::TCP))?;
    sock.set_reuse_address(true)?;
    sock.set_nonblocking(true)?;
    sock.bind(&SockAddr::from(addr))?;
    sock.listen(1024)?;
    let std_listener: std::net::TcpListener = sock.into();
    TcpListener::from_std(std_listener)
}

/// Runs all configured `listen` rules until `shutdown_rx` signals `true`.
pub async fn run_server(
    cfg: WsConfig,
    mut shutdown_rx: watch::Receiver<bool>,
) -> Result<(), String> {
    init_peers_dir();
    let slots = Arc::new(Semaphore::new(cfg.max_connections.max(1)));
    let mut tasks = Vec::with_capacity(cfg.listen.len());

    for rule in cfg.listen {
        let bind_str = if rule.listen_host.contains(':') && !rule.listen_host.starts_with('[') {
            format!("[{}]:{}", rule.listen_host, rule.listen_port)
        } else {
            format!("{}:{}", rule.listen_host, rule.listen_port)
        };
        let addr: SocketAddr = bind_str
            .parse()
            .map_err(|e| format!("invalid listen address '{bind_str}': {e}"))?;
        let listener = bind_tcp_listener(addr)
            .map_err(|e| format!("failed to bind '{addr}': {e}"))?;

        eprintln!(
            "[ws-rs] listening on {} -> {}:{}",
            listener.local_addr().unwrap_or(addr),
            rule.target_host,
            rule.target_port
        );

        let target_addr = if rule.target_host.contains(':') && !rule.target_host.starts_with('[') {
            format!("[{}]:{}", rule.target_host, rule.target_port)
        } else {
            format!("{}:{}", rule.target_host, rule.target_port)
        };
        let target_addr = Arc::new(target_addr);
        let verbose = cfg.verbose;
        let idle_timeout = cfg.idle_timeout;
        let slots = Arc::clone(&slots);
        let mut task_shutdown = shutdown_rx.clone();

        let task = tokio::spawn(async move {
            loop {
                let accept_res = tokio::select! {
                    biased;
                    _ = task_shutdown.changed() => break,
                    res = listener.accept() => res,
                };
                match accept_res {
                    Ok((client, peer)) => match Arc::clone(&slots).try_acquire_owned() {
                        Ok(permit) => {
                            configure_tcp_socket(&client);
                            let target = Arc::clone(&target_addr);
                            tokio::spawn(async move {
                                let _permit = permit;
                                if let Err(e) =
                                    handle_client(client, peer, &target, idle_timeout, verbose)
                                        .await
                                {
                                    if verbose >= 2 {
                                        eprintln!("[ws-rs] {peer} -> {target} closed: {e}");
                                    }
                                }
                            });
                        }
                        Err(_) => {
                            if verbose >= 1 {
                                eprintln!("[ws-rs] max connections reached, dropping {peer}");
                            }
                            drop(client);
                        }
                    },
                    Err(e) => {
                        eprintln!("[ws-rs] accept error: {e}");
                        tokio::select! {
                            biased;
                            _ = task_shutdown.changed() => break,
                            _ = tokio::time::sleep(ACCEPT_ERROR_BACKOFF) => {}
                        }
                    }
                }
            }
        });
        tasks.push(task);
    }

    let _ = shutdown_rx.changed().await;
    for t in tasks {
        let _ = t.await;
    }
    Ok(())
}

async fn handle_client(
    mut client: TcpStream,
    peer: SocketAddr,
    target_addr: &str,
    idle_timeout: Duration,
    verbose: u8,
) -> io::Result<()> {
    let mut buf = Vec::with_capacity(1024);
    let mut tmp = [0u8; 2048];

    // 1. Read initial bytes (optional HAProxy PROXY v1 line, then HTTP Upgrade or raw TCP payload).
    let mut proxy_real_ip: Option<String> = None;
    let mut proxy_checked = false;
    let (is_http, header_end) = timeout(HANDSHAKE_TIMEOUT, async {
        loop {
            let n = client.read(&mut tmp).await?;
            if n == 0 {
                return Err(io::Error::new(
                    io::ErrorKind::UnexpectedEof,
                    "EOF before handshake",
                ));
            }
            buf.extend_from_slice(&tmp[..n]);

            if !proxy_checked {
                if buf.starts_with(b"PROXY ") {
                    if let Some((rip, consumed)) = strip_proxy_v1(&buf) {
                        proxy_real_ip = rip;
                        buf.drain(..consumed);
                        proxy_checked = true;
                        if buf.is_empty() {
                            continue;
                        }
                    } else if buf.len() > 256 {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            "invalid PROXY v1 header",
                        ));
                    } else {
                        continue;
                    }
                } else if buf.len() >= 6 {
                    proxy_checked = true;
                } else {
                    continue;
                }
            }

            if buf.len() >= 4 && !looks_like_http(&buf) {
                return Ok((false, 0));
            }
            if let Some(pos) = find_header_end(&buf) {
                return Ok((true, pos));
            }
            if buf.len() > MAX_HTTP_HEADER_BYTES {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "HTTP header too large",
                ));
            }
        }
    })
    .await
    .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "handshake timeout"))??;

    // 2. Dial target backend (Dropbear SSH / OpenVPN).
    let mut target = timeout(DIAL_TIMEOUT, TcpStream::connect(target_addr))
        .await
        .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "target dial timeout"))??;
    configure_tcp_socket(&target);

    let local_port = target.local_addr().ok().map(|a| a.port());
    let mut effective_ip = proxy_real_ip.unwrap_or_else(|| peer.ip().to_string());
    let _peer_guard: PeerMapGuard;

    if is_http {
        let parsed = parse_http_headers(&buf[..header_end]);
        if let Some(hdr_ip) = parsed.real_ip {
            effective_ip = hdr_ip;
        }
        _peer_guard = PeerMapGuard::register(local_port, &effective_ip);

        let resp = build_101_response(parsed.ws_key.as_deref());
        client.write_all(&resp).await?;

        if verbose >= 1 {
            eprintln!("[ws-rs] {effective_ip} upgraded -> {target_addr}");
        }

        // Handle [split] double-header payloads (e.g. BMOVE/CONNECT followed by GET Upgrade)
        // as well as early-data bytes sent immediately after \r\n\r\n.
        let mut leftover = buf[(header_end + 4)..].to_vec();
        if !parsed.has_upgrade {
            if leftover.is_empty() {
                if let Ok(Ok(n)) = timeout(Duration::from_millis(120), client.read(&mut tmp)).await {
                    if n > 0 {
                        leftover.extend_from_slice(&tmp[..n]);
                    }
                }
            }
            if looks_like_http(&leftover) {
                while find_header_end(&leftover).is_none() && leftover.len() <= MAX_HTTP_HEADER_BYTES {
                    match timeout(HANDSHAKE_TIMEOUT, client.read(&mut tmp)).await {
                        Ok(Ok(0)) | Err(_) => break,
                        Ok(Ok(n)) => leftover.extend_from_slice(&tmp[..n]),
                        Ok(Err(e)) => return Err(e),
                    }
                }
                if let Some(pos2) = find_header_end(&leftover) {
                    let parsed2 = parse_http_headers(&leftover[..pos2]);
                    if parsed2.ws_key.is_some() {
                        let resp2 = build_101_response(parsed2.ws_key.as_deref());
                        client.write_all(&resp2).await?;
                    }
                    leftover = leftover[(pos2 + 4)..].to_vec();
                }
            }
        }
        if !leftover.is_empty() {
            target.write_all(&leftover).await?;
        }
    } else {
        _peer_guard = PeerMapGuard::register(local_port, &effective_ip);
        if verbose >= 1 {
            eprintln!("[ws-rs] {effective_ip} raw passthrough -> {target_addr}");
        }
        target.write_all(&buf).await?;
    }

    // Drop header buffer before entering long-lived relay loop to minimize per-connection RAM.
    drop(buf);

    // 3. Bidirectional TCP relay with idle watchdog.
    relay_with_idle_timeout(&mut client, &mut target, idle_timeout).await
}

async fn relay_with_idle_timeout(
    client: &mut TcpStream,
    target: &mut TcpStream,
    idle_timeout: Duration,
) -> io::Result<()> {
    let active = Arc::new(AtomicBool::new(false));
    let mut tracked_target = ActivityStream {
        inner: target,
        active: Arc::clone(&active),
    };
    let mut tick = tokio::time::interval(idle_timeout);
    tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
    tick.tick().await;

    tokio::select! {
        _ = tokio::io::copy_bidirectional(client, &mut tracked_target) => {}
        _ = async {
            loop {
                tick.tick().await;
                if !active.swap(false, Ordering::Relaxed) {
                    break;
                }
            }
        } => {}
    }
    Ok(())
}

struct ActivityStream<'a> {
    inner: &'a mut TcpStream,
    active: Arc<AtomicBool>,
}

impl AsyncRead for ActivityStream<'_> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let before = buf.filled().len();
        let res = Pin::new(&mut *self.inner).poll_read(cx, buf);
        if let Poll::Ready(Ok(())) = &res {
            if buf.filled().len() > before {
                self.active.store(true, Ordering::Relaxed);
            }
        }
        res
    }
}

impl AsyncWrite for ActivityStream<'_> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        let res = Pin::new(&mut *self.inner).poll_write(cx, buf);
        if let Poll::Ready(Ok(n)) = &res {
            if *n > 0 {
                self.active.store(true, Ordering::Relaxed);
            }
        }
        res
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut *self.inner).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut *self.inner).poll_shutdown(cx)
    }
}

/// Helper used by tests to build a single-rule server config quickly.
pub fn single_rule_config(rule: ListenRule) -> WsConfig {
    WsConfig {
        listen: vec![rule],
        ..WsConfig::default()
    }
}
