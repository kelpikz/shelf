//! Site management commands. All writes use the CLI key.

use crate::{current_key, ui};
use anstream::println;
use anyhow::{Result, bail};
use shelf_core::client::{Client, Site, SiteChange, Visibility};
use std::io::{self, BufRead, Write};

pub(super) fn connection(server: &str) -> Result<(Client, String)> {
    let Some(key) = current_key(server)? else {
        bail!("You are not logged in to {server}. Run: shelf login");
    };
    Ok((Client::new(server)?, key))
}

pub fn list(server: &str, all: bool) -> Result<()> {
    let (client, key) = connection(server)?;
    let sites = client.list_sites(&key, all)?;
    if sites.is_empty() {
        ui::dim("No Sites.");
        return Ok(());
    }
    let rows: Vec<_> = sites
        .iter()
        .map(|site| {
            let path = site.path.escape_debug().to_string();
            let visibility = format!(
                "{}{}",
                site.visibility.as_str(),
                if site.archived { " / archived" } else { "" }
            );
            (path, visibility, site)
        })
        .collect();
    let path_width = rows
        .iter()
        .map(|(path, _, _)| path.len())
        .max()
        .unwrap()
        .max(4);
    let visibility_width = rows
        .iter()
        .map(|(_, visibility, _)| visibility.len())
        .max()
        .unwrap()
        .max(10);
    // The NAME column shows only when a Site has a name.
    let names: Vec<String> = sites
        .iter()
        .map(|s| s.name.escape_debug().to_string())
        .collect();
    let name_width = names.iter().map(|n| n.chars().count()).max().unwrap();
    let name_column = |name: &str| {
        if name_width == 0 {
            String::new()
        } else {
            let pad = name_width.max(4) - name.chars().count();
            format!("{name}{:pad$}  ", "")
        }
    };
    let bold = ui::BOLD;
    println!(
        "{bold}{:<path_width$}  {}{:<visibility_width$}  URL{bold:#}",
        "SITE",
        name_column("NAME"),
        "VISIBILITY"
    );
    for ((path, visibility, site), name) in rows.into_iter().zip(&names) {
        let style = match site.visibility {
            Visibility::Public | Visibility::Unlisted => ui::GOOD,
            Visibility::Private => ui::WARN,
        };
        println!(
            "{path:<path_width$}  {}{style}{visibility:<visibility_width$}{style:#}  {}",
            name_column(name),
            site.url.escape_debug()
        );
    }
    Ok(())
}

fn show(site: &Site) {
    println!(
        "{}  {}{}  {}",
        site.path.escape_debug(),
        site.visibility.as_str(),
        if site.archived { " / archived" } else { "" },
        site.url.escape_debug()
    );
}

pub fn change(server: &str, path: &str, change: SiteChange) -> Result<()> {
    let (client, key) = connection(server)?;
    let site = client.change_site(&key, path, change)?;
    ui::ok("Site updated.");
    show(&site);
    Ok(())
}

/// A Site always has a name, so --name cannot be empty.
pub fn check_name(name: Option<&str>) -> Result<()> {
    if name.is_some_and(|n| n.trim().is_empty()) {
        bail!("A Site needs a name. --name cannot be empty.");
    }
    Ok(())
}

/// With no flags, shows the name and description; with flags, changes them.
pub fn info(
    server: &str,
    path: &str,
    name: Option<String>,
    description: Option<String>,
) -> Result<()> {
    check_name(name.as_deref())?;
    let (client, key) = connection(server)?;
    let site = if name.is_none() && description.is_none() {
        let Some(site) = client.check_path(&key, path)? else {
            bail!("No Site at this path.");
        };
        site
    } else {
        let site = client.change_site(&key, path, SiteChange::info(name, description))?;
        ui::ok("Site updated.");
        site
    };
    show(&site);
    println!("Name: {}", or_none(&site.name));
    println!("Description: {}", or_none(&site.description));
    Ok(())
}

fn or_none(s: &str) -> String {
    if s.is_empty() {
        "(none)".to_owned()
    } else {
        s.escape_debug().to_string()
    }
}

pub fn delete(server: &str, path: &str) -> Result<()> {
    let (client, key) = connection(server)?;
    let Some(site) = client.check_path(&key, path)? else {
        bail!("No Site at this path.");
    };
    show(&site);
    eprintln!("This deletes the Site and its files for ever.");
    eprint!("Type {} to delete it: ", path.escape_debug());
    io::stderr().flush()?;
    let mut answer = String::new();
    io::stdin().lock().read_line(&mut answer)?;
    if answer.trim_end_matches(['\r', '\n']) != path {
        ui::dim("Delete cancelled.");
        return Ok(());
    }
    client.delete_site(&key, path)?;
    ui::ok(format_args!("Deleted {}", path.escape_debug()));
    Ok(())
}
