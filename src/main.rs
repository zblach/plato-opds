mod opds;
mod plato;

use std::{
    collections::HashMap,
    env,
    fmt::Display,
    fs::{self, File},
    io::{self, Write},
    path::{Path, PathBuf},
    str::FromStr,
    sync::{
        atomic::{AtomicBool, Ordering},
        Arc,
    },
    time::Duration,
};

use anyhow::{format_err, Context, Error};
use chrono::{Datelike, Local, Utc};
use reqwest::blocking::Client;
use serde::{de, Deserialize, Deserializer, Serialize};
use serde_json::json;
use url::Url;

use crate::opds::{Entry, Feed, Instance, Link};

const SETTINGS_PATH: &str = "Settings.toml";

fn trace(msg: &str) {
    let trace_path = env::var_os("PLATO_OPDS_TRACE")
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from("/mnt/onboard/.adds/plato/opds_trace.log"));

    if let Ok(mut f) = fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(trace_path)
    {
        let _ = writeln!(f, "[{}] {}", Local::now().format("%H:%M:%S"), msg);
    } else {
        eprintln!("[{}] {}", Local::now().format("%H:%M:%S"), msg);
    }
}

fn error_log_path() -> PathBuf {
    env::var_os("PLATO_OPDS_ERROR")
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from("/mnt/onboard/.adds/plato/opds_error.txt"))
}

fn record_error(message: &str) {
    let path = error_log_path();
    if let Some(parent) = path.parent() {
        let _ = fs::create_dir_all(parent);
    }
    let _ = fs::write(path, message);
}

fn install_panic_hook() {
    std::panic::set_hook(Box::new(|info| {
        let message = format!("PANIC: {}\n{}", info, std::backtrace::Backtrace::force_capture());
        trace(&message);
        record_error(&message);
        eprintln!("{}", message);
    }));
}

fn safe_file_stem(identifier: &str) -> Option<String> {
    let identifier = identifier.strip_prefix("urn:uuid:").unwrap_or(identifier);
    let stem: String = identifier
        .chars()
        .map(|ch| {
            if ch.is_ascii_alphanumeric() || matches!(ch, '-' | '_' | '.') {
                ch
            } else {
                '_'
            }
        })
        .collect();

    (!stem.is_empty()).then_some(stem)
}

fn document_directory(save_path: &Path, instance_path: &Path, use_server_name: bool) -> PathBuf {
    if use_server_name {
        instance_path.to_path_buf()
    } else {
        save_path.to_path_buf()
    }
}

/// RAII lockfile guard stored in `/tmp` to prevent concurrent sync runs.
struct SyncLock(PathBuf);

impl SyncLock {
    fn acquire() -> Option<Self> {
        let lock_path = PathBuf::from("/tmp/plato-opds.lock");
        if let Ok(pid_str) = fs::read_to_string(&lock_path) {
            let pid = pid_str.trim();
            if !pid.is_empty() && Path::new(&format!("/proc/{}", pid)).exists() {
                return None;
            }
        }
        fs::write(&lock_path, std::process::id().to_string()).ok()?;
        Some(SyncLock(lock_path))
    }
}

impl Drop for SyncLock {
    fn drop(&mut self) {
        let _ = fs::remove_file(&self.0);
    }
}

/// Holds the settings for the application converted from a TOML file.
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(default, rename_all = "kebab-case")]
struct Settings {
    servers: HashMap<String, Instance>,
    preferred_file_types: Vec<String>,
    use_server_name_directories: bool,
    organize_by_file_type: bool,
    organization: HashMap<String, String>,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            servers: HashMap::new(),
            preferred_file_types: vec!["application/epub+zip".to_string()],
            use_server_name_directories: true,
            organize_by_file_type: true,
            organization: {
                let mut map = HashMap::new();
                map.insert("epub".to_string(), "Books".to_string());
                map.insert("cbz".to_string(), "Comics".to_string());
                map.insert("pdf".to_string(), "Documents".to_string());
                map
            },
        }
    }
}

#[derive(PartialEq, Debug, Clone)]
enum FileType {
    Epub,
    Cbz,
    Pdf,
    Other(String),
}

impl FromStr for FileType {
    type Err = Error;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        match s {
            "application/epub+zip" => Ok(FileType::Epub),
            "application/x-cbz" => Ok(FileType::Cbz),
            "application/pdf" => Ok(FileType::Pdf),
            _ => Ok(FileType::Other(s.to_string())),
        }
    }
}

#[derive(PartialEq, Debug, Clone, Serialize)]
enum LinkType {
    Acquisition,
    Cover,
    Thumbnail,
    Sample,
    OpenAccess,
    Borrow,
    Buy,
    Subscribe,
    Next,
    Other(String),
}

impl FromStr for LinkType {
    type Err = Error;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        match s {
            "http://opds-spec.org/acquisition" => Ok(LinkType::Acquisition),
            "http://opds-spec.org/image" => Ok(LinkType::Cover),
            "http://opds-spec.org/image/thumbnail" => Ok(LinkType::Thumbnail),
            "http://opds-spec.org/acquisition/sample" => Ok(LinkType::Sample),
            "http://opds-spec.org/acquisition/preview" => Ok(LinkType::Sample),
            "http://opds-spec.org/acquisition/open-access" => Ok(LinkType::OpenAccess),
            "http://opds-spec.org/acquisition/borrow" => Ok(LinkType::Borrow),
            "http://opds-spec.org/acquisition/buy" => Ok(LinkType::Buy),
            "http://opds-spec.org/acquisition/subscribe" => Ok(LinkType::Subscribe),
            "next" => Ok(LinkType::Next),
            _ => Ok(LinkType::Other(s.to_string())),
        }
    }
}

impl<'de> Deserialize<'de> for LinkType {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        let s = String::deserialize(deserializer)?;
        FromStr::from_str(&s).map_err(de::Error::custom)
    }
}

struct EntryResult {
    pub link: Link,
    pub file_extension: FileExtension,
    pub entry: Entry,
    pub save_path: PathBuf,
}

#[derive(Eq, Hash, PartialEq, Debug, Clone)]
enum FileExtension {
    Epub,
    Cbz,
    Pdf,
    Other(String),
}

impl FromStr for FileExtension {
    type Err = Error;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        match s {
            "epub" => Ok(FileExtension::Epub),
            "cbz" => Ok(FileExtension::Cbz),
            "pdf" => Ok(FileExtension::Pdf),
            _ => Ok(FileExtension::Other(s.to_string())),
        }
    }
}

impl Display for FileExtension {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let str = match *self {
            FileExtension::Epub => "epub".to_string(),
            FileExtension::Cbz => "cbz".to_string(),
            FileExtension::Pdf => "pdf".to_string(),
            FileExtension::Other(ref s) => s.to_string(),
        };
        write!(f, "{}", str)
    }
}

impl From<&FileType> for FileExtension {
    fn from(file_type: &FileType) -> Self {
        match file_type {
            FileType::Epub => FileExtension::Epub,
            FileType::Cbz => FileExtension::Cbz,
            FileType::Pdf => FileExtension::Pdf,
            FileType::Other(s) => FileExtension::Other(s.clone()),
        }
    }
}

fn print_sync_notification(server_name: &String, results: &[EntryResult]) {
    if results.is_empty() {
        return;
    }

    plato::show_notification(&format!(
        "Downloading {} new documents found on '{}'",
        results.len(),
        server_name
    ));

    results
        .iter()
        .fold(HashMap::new(), |mut map, result| {
            *map.entry(result.file_extension.clone()).or_insert(0) += 1;
            map
        })
        .iter()
        .for_each(|(file_extension, count)| {
            plato::show_notification(&format!(
                "Downloading {} new {}'s",
                count,
                file_extension.to_string()
            ));
        });
}

fn sync_progress_message(completed: usize, total: usize) -> String {
    let total = total.max(1);
    let completed = completed.min(total);
    let filled = completed.saturating_mul(10) / total;
    format!(
        "OPDS sync [{}{}] {}/{}",
        "#".repeat(filled),
        "-".repeat(10 - filled),
        completed,
        total
    )
}

fn report_sync_progress(completed: usize, total: usize, stride: usize) {
    if total > 0 && (completed == total || completed % stride == 0) {
        plato::show_notification(&sync_progress_message(completed, total));
    }
}

fn load_and_process_opds() -> Result<(), Error> {
    let raw_args: Vec<String> = env::args().collect();
    trace(&format!("args: {:?}", raw_args));

    let mut args = raw_args.into_iter().skip(1);
    let library_path = PathBuf::from(
        args.next()
            .ok_or_else(|| format_err!("missing argument: library path"))?,
    );
    let save_path = PathBuf::from(
        args.next()
            .ok_or_else(|| format_err!("missing argument: save path"))?,
    );
    let wifi = args
        .next()
        .ok_or_else(|| format_err!("missing argument: wifi status"))
        .and_then(|v| v.parse::<bool>().map_err(Into::into))?;
    let online = args
        .next()
        .ok_or_else(|| format_err!("missing argument: online status"))
        .and_then(|v| v.parse::<bool>().map_err(Into::into))?;

    let _lock = match SyncLock::acquire() {
        Some(lock) => {
            trace("lock acquired");
            lock
        }
        None => {
            trace("lock already held, exiting");
            plato::show_notification("OPDS sync is already running.");
            return Ok(());
        }
    };

    let sigterm = Arc::new(AtomicBool::new(false));
    signal_hook::flag::register(signal_hook::consts::SIGTERM, Arc::clone(&sigterm))?;

    let settings_path = match env::var_os("PLATO_OPDS_SETTINGS") {
        Some(path) => PathBuf::from(path),
        None => env::current_exe()?
            .parent()
            .unwrap_or_else(|| Path::new("."))
            .join(SETTINGS_PATH),
    };
    trace(&format!("loading settings from {}", settings_path.display()));

    let settings: Settings = load_toml::<Settings, _>(&settings_path)
        .with_context(|| format!("can't load settings from {}", settings_path.display()))?;
    trace(&format!("settings loaded ({} servers)", settings.servers.len()));

    if settings.servers.is_empty() {
        trace("no OPDS servers configured");
        plato::show_notification("No OPDS servers configured.");
        return Ok(());
    }

    if !online {
        trace(&format!("not online (wifi={}), waiting on stdin", wifi));
        if !wifi {
            plato::show_notification("Establishing a network connection.");
            plato::set_wifi(true);
        } else {
            plato::show_notification("Waiting for the network to come up.");
        }
        let (line_tx, line_rx) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            let mut line = String::new();
            let result = io::stdin().read_line(&mut line).map(|bytes| (bytes, line));
            let _ = line_tx.send(result);
        });

        let (bytes, line) = loop {
            if sigterm.load(Ordering::Relaxed) {
                trace("sigterm received while waiting for network");
                return Ok(());
            }

            match line_rx.recv_timeout(Duration::from_millis(100)) {
                Ok(result) => break result?,
                Err(std::sync::mpsc::RecvTimeoutError::Timeout) => continue,
                Err(std::sync::mpsc::RecvTimeoutError::Disconnected) => {
                    return Err(format_err!("stdin reader stopped unexpectedly"));
                }
            }
        };
        trace(&format!("stdin read {} bytes: {:?}", bytes, line));
        if bytes == 0 {
            plato::show_notification("Wi-Fi connection failed or timed out.");
            return Ok(());
        }
        plato::show_notification("Network event received; fetching catalog.");
    }

    if !save_path.exists() {
        fs::create_dir(&save_path)?;
    }

    let client = Client::builder()
        .user_agent("Plato-OPDS/0.1.0")
        .timeout(Duration::from_secs(15))
        .build()?;
    if settings.use_server_name_directories {
        for name in settings.servers.keys() {
            let instance_path = save_path.join(name);
            if !instance_path.exists() {
                fs::create_dir(&instance_path)?;
            }
        }
    }

    for (name, instance) in &settings.servers {
        if sigterm.load(Ordering::Relaxed) {
            trace("sigterm received");
            break;
        }

        let instance_path = save_path.join(name);
        let username = &instance.username.clone().unwrap_or("admin".to_string());
        let password = instance.password.as_ref();

        let mut page = 1;
        trace(&format!("fetching '{}' page 1: {}", name, instance.url));
        plato::show_notification(&format!("Fetching '{}' catalog page {}...", name, page));

        let response = client
            .get(&instance.url)
            .basic_auth(username, password)
            .send()?
            .error_for_status()?;
        trace(&format!("page 1 status: {}", response.status()));

        let xml = response.text()?;
        trace(&format!("page 1 bytes: {}", xml.len()));
        let mut feed = quick_xml::de::from_str::<Feed>(&xml)?;
        trace(&format!("page 1 parsed {} entries", feed.entries.len()));

        while let Some(next_link) = feed
            .links
            .iter()
            .find(|link| link.rel == Some(LinkType::Next))
        {
            if sigterm.load(Ordering::Relaxed) {
                break;
            }

            page += 1;
            plato::show_notification(&format!("Fetching '{}' catalog page {}...", name, page));

            let url_string = next_link.href.as_deref().ok_or_else(|| {
                format_err!("paginated link is missing href")
            })?;
            let url = Url::parse(&instance.url)?.join(url_string)?;

            trace(&format!("fetching page {}: {}", page, url));
            let response = client
                .get(url)
                .basic_auth(username, password)
                .send()?
                .error_for_status()?;
            let xml = response.text()?;
            let next_feed = quick_xml::de::from_str::<Feed>(&xml)?;
            trace(&format!("page {} parsed {} entries", page, next_feed.entries.len()));
            feed.entries.extend(next_feed.entries);
            feed.links = next_feed.links;
        }

        trace(&format!("total entries collected: {}", feed.entries.len()));

        let results: Vec<EntryResult> = feed
            .entries
            .into_iter()
            .filter_map(|entry| {
                let file_types = settings.preferred_file_types.clone();

                let link = file_types
                    .into_iter()
                    .find_map(|file_type| {
                        entry.links.clone().into_iter().flatten().find(|link| {
                            link.rel == Some(LinkType::Acquisition)
                                && link.file_type == Some(file_type.clone())
                        })
                    })
                    .ok_or_else(|| format_err!("no acquisition link found"));

                let file_stem = safe_file_stem(&entry.id)?;

                if let Err(err) = link {
                    plato::show_notification(&format!(
                        "Error downloading '{}': {:#}.",
                        entry.title, err
                    ));
                    return None;
                }

                let file_type_string = link.as_ref().ok()?.file_type.clone()?;
                let file_type = FileType::from_str(&file_type_string).ok()?;
                let file_extension = FileExtension::from(&file_type);
                let file_name = format!("{}.{}", file_stem, file_extension.to_string());

                let mut doc_path = document_directory(
                    &save_path,
                    &instance_path,
                    settings.use_server_name_directories,
                );

                doc_path = if settings.organize_by_file_type {
                    let extension = file_extension.to_string();

                    match settings.organization.get(&extension) {
                        Some(directory) => {
                            let organized_path = doc_path.join(directory);
                            if !organized_path.exists() {
                                fs::create_dir_all(&organized_path).ok()?
                            }
                            organized_path
                        }
                        None => doc_path,
                    }
                } else {
                    doc_path
                };

                doc_path = doc_path.join(file_name);

                if doc_path.exists() {
                    return None;
                }

                Some(EntryResult {
                    link: link.ok()?,
                    file_extension,
                    entry,
                    save_path: doc_path,
                })
            })
            .collect();

        trace(&format!("new documents to download: {}", results.len()));
        print_sync_notification(name, &results);
        let is_empty = results.is_empty();
        let total = results.len();
        let progress_stride = total.saturating_add(9) / 10;

        if total > 0 {
            plato::show_notification(&sync_progress_message(0, total));
        }

        for (index, result) in results.into_iter().enumerate() {
            if sigterm.load(Ordering::Relaxed) {
                break;
            }

            let doc_path = result.save_path;
            if doc_path.exists() {
                report_sync_progress(index + 1, total, progress_stride);
                continue;
            }

            let href = result.link.href.as_deref().ok_or(format_err!(
                "no href found for link in '{}'",
                result.entry.title
            ))?;
            let url = Url::parse(&instance.url)?.join(href)?;
            let mut file = File::create(&doc_path)?;

            let response = client
                .get(url)
                .basic_auth(username, password)
                .send()
                .and_then(|response| response.error_for_status())
                .and_then(|mut response| response.copy_to(&mut file));

            if let Err(err) = response {
                trace(&format!("download error '{}': {:#}", result.entry.title, err));
                plato::show_notification(&format!(
                    "Error downloading '{}': {:#}.",
                    result.entry.title, err
                ));
                fs::remove_file(doc_path).ok();
                report_sync_progress(index + 1, total, progress_stride);
                continue;
            }

            if let Ok(path) = doc_path.strip_prefix(&library_path) {
                let file_info = json!({
                    "path": path,
                    "kind": result.file_extension.to_string(),
                    "size": file.metadata().ok().map_or(0, |m| m.len()),
                });

                let author = result
                    .entry
                    .authors
                    .into_iter()
                    .flat_map(|authors| authors.into_iter())
                    .next()
                    .map_or("Unknown Author".to_string(), |author| author.name);

                let year = match result.entry.published {
                    Some(date) => date.year().to_string(),
                    None => "".to_string(),
                };

                let updated_at = Utc::now();

                let mut read_state = json!({
                    "opened": updated_at.with_timezone(&Local)
                                       .format("%Y-%m-%d %H:%M:%S")
                                       .to_string(),
                    "currentPage": 0,
                    "PagesCount": 1,
                    "finished": false,
                    "dithered": "false"
                });

                if instance.url.contains("/readbooks") {
                    *read_state.pointer_mut("/finished").unwrap() = true.into();
                }

                let info = json!({
                    "title": result.entry.title,
                    "author": author,
                    "year": year,
                    "identifier": result.entry.id,
                    "added": updated_at.with_timezone(&Local)
                                       .format("%Y-%m-%d %H:%M:%S")
                                       .to_string(),
                    "file": file_info,
                    "reader": read_state
                });

                plato::add_document(info);
            }

            report_sync_progress(index + 1, total, progress_stride);
        }

        trace("sync loop complete");
        if !is_empty {
            plato::show_notification(&format!("Finished syncing with '{}'", name));
        } else {
            plato::show_notification(&format!("No new documents found on '{}'", name));
        }
    }

    Ok(())
}

fn main() -> Result<(), Error> {
    trace("=== plato-opds started ===");
    install_panic_hook();
    plato::show_notification("OPDS sync started.");
    if let Err(err) = load_and_process_opds() {
        trace(&format!("ERROR: {:#}", err));
        eprintln!("Error: {:#}", err);
        plato::show_notification(&format!("Error: {err}"));
        record_error(&format!("{:#}", err));
        return Err(err);
    }

    trace("=== plato-opds finished ===");
    Ok(())
}

pub fn load_toml<T, P: AsRef<Path>>(path: P) -> Result<T, Error>
where
    for<'a> T: Deserialize<'a>,
{
    let s = fs::read_to_string(path.as_ref())
        .with_context(|| format!("can't read file {}", path.as_ref().display()))?;
    toml::from_str(&s)
        .with_context(|| format!("can't parse TOML content from {}", path.as_ref().display()))
        .map_err(Into::into)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bookorbit_identifiers_make_safe_file_names() {
        assert_eq!(
            safe_file_stem("urn:bookorbit:book:1001").as_deref(),
            Some("urn_bookorbit_book_1001")
        );
        assert_eq!(
            safe_file_stem("urn:uuid:550e8400-e29b-41d4-a716-446655440000").as_deref(),
            Some("550e8400-e29b-41d4-a716-446655440000")
        );
        assert_eq!(safe_file_stem("../"), Some(".._".to_string()));
    }

    #[test]
    fn relative_download_url_preserves_query() {
        let base = Url::parse("https://catalog.example/api/v1/opds/catalog?page=1").unwrap();
        let resolved = base
            .join("/api/v1/opds/1001/download?fileId=1828&variant=audioless_epub")
            .unwrap();

        assert_eq!(resolved.path(), "/api/v1/opds/1001/download");
        assert_eq!(
            resolved.query(),
            Some("fileId=1828&variant=audioless_epub")
        );
    }

    #[test]
    fn sync_progress_uses_dynamic_counts() {
        assert_eq!(sync_progress_message(0, 38), "OPDS sync [----------] 0/38");
        assert_eq!(sync_progress_message(19, 38), "OPDS sync [#####-----] 19/38");
        assert_eq!(sync_progress_message(38, 38), "OPDS sync [##########] 38/38");
    }

    #[test]
    fn server_directory_setting_selects_expected_download_path() {
        let save_path = Path::new("/library/.opds");
        let instance_path = save_path.join("enyo");

        assert_eq!(
            document_directory(save_path, &instance_path, false),
            save_path
        );
        assert_eq!(
            document_directory(save_path, &instance_path, true),
            instance_path
        );
    }
}
