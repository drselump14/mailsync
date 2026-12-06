//! mailsync-html: render an email's HTML (stdin) to a PNG (stdout) with
//! Blitz, for the mailsync tui mail reader.
//!
//!   mailsync-html [--width PX] [--scale S] [--max-height PX] [--remote]
//!
//! --width is the output width in device pixels, --scale the device pixels
//! per CSS pixel (layout width = width / scale). By default nothing is
//! fetched from the network (remote images and stylesheets stay blank,
//! so senders can't tell the mail was opened); data: URLs still load.
//! --remote fetches remote resources too.

use anyrender::{AntiAliasing, PaintScene as _, render_to_buffer};
use anyrender_vello_cpu::VelloCpuImageRenderer;
use blitz_dom::{DocumentConfig, util::Color};
use blitz_html::HtmlDocument;
use blitz_paint::paint_scene;
use blitz_traits::net::{Bytes, NetHandler, NetProvider, Request};
use blitz_traits::shell::{ColorScheme, Viewport};
use peniko::Fill;
use peniko::kurbo::Rect;
use std::io::{Read, Write};
use std::sync::Arc;
use std::time::{Duration, Instant};

/// Serves data: URLs only; everything else fails (no network).
struct LocalOnly;

impl NetProvider for LocalOnly {
    fn fetch(&self, _doc_id: usize, request: Request, handler: Box<dyn NetHandler>) {
        let url = request.url.to_string();
        if request.url.scheme() == "data" {
            if let Ok(d) = data_url::DataUrl::process(&url) {
                if let Ok((body, _)) = d.decode_to_vec() {
                    handler.bytes(url, Bytes::from(body));
                    return;
                }
            }
        }
        handler.error(url, "blocked: remote content is off".into());
    }
}

struct Args {
    width: u32,
    scale: f64,
    max_height: u32,
    remote: bool,
}

fn args() -> Args {
    let mut a = Args { width: 1200, scale: 2.0, max_height: 12000, remote: false };
    let mut it = std::env::args().skip(1);
    while let Some(k) = it.next() {
        let mut val = || it.next().unwrap_or_else(|| die(&format!("{k} needs a value")));
        match k.as_str() {
            "--width" => a.width = val().parse().unwrap_or_else(|_| die("bad --width")),
            "--scale" => a.scale = val().parse().unwrap_or_else(|_| die("bad --scale")),
            "--max-height" => a.max_height = val().parse().unwrap_or_else(|_| die("bad --max-height")),
            "--remote" => a.remote = true,
            "-h" | "--help" => {
                println!("usage: mailsync-html [--width PX] [--scale S] [--max-height PX] [--remote] < mail.html > out.png");
                std::process::exit(0);
            }
            _ => die(&format!("unknown argument {k}")),
        }
    }
    a.width = a.width.clamp(100, 8000);
    a.scale = a.scale.clamp(0.5, 4.0);
    a
}

fn die(msg: &str) -> ! {
    eprintln!("mailsync-html: {msg}");
    std::process::exit(2)
}

#[tokio::main]
async fn main() {
    let a = args();
    let mut html = String::new();
    if let Err(e) = std::io::stdin().read_to_string(&mut html) {
        die(&format!("read stdin: {e}"));
    }

    let view_h = 800u32;
    let remote = a.remote.then(|| Arc::new(blitz_net::Provider::new(None)));
    let net: Arc<dyn NetProvider> = match &remote {
        Some(p) => Arc::clone(p) as _,
        None => Arc::new(LocalOnly),
    };
    let mut doc = HtmlDocument::from_html(
        &html,
        DocumentConfig {
            net_provider: Some(net),
            viewport: Some(Viewport::new(a.width, (view_h as f64 * a.scale) as u32, a.scale as f32, ColorScheme::Light)),
            ..Default::default()
        },
    );

    // Let remote resources arrive, for at most a few seconds.
    if let Some(p) = &remote {
        let start = Instant::now();
        loop {
            doc.resolve(0.0);
            if p.is_empty() || start.elapsed() > Duration::from_secs(8) {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    }
    doc.as_mut().resolve(0.0);

    let content_h = doc.as_ref().root_element().final_layout().size.height as f64;
    let w = a.width;
    let h = ((content_h.max(1.0) * a.scale) as u32).clamp(1, a.max_height);
    let buf = render_to_buffer::<VelloCpuImageRenderer, _>(
        |scene| {
            scene.fill(Fill::NonZero, Default::default(), Color::WHITE, Default::default(),
                &Rect::new(0.0, 0.0, w as f64, h as f64), AntiAliasing::Enabled);
            paint_scene(scene, doc.as_mut(), a.scale, w, h, 0, 0);
        },
        w,
        h,
    );

    let out = std::io::stdout();
    let mut out = out.lock();
    let mut enc = png::Encoder::new(&mut out, w, h);
    enc.set_color(png::ColorType::Rgba);
    enc.set_depth(png::BitDepth::Eight);
    let mut wr = enc.write_header().unwrap_or_else(|e| die(&format!("png: {e}")));
    wr.write_image_data(&buf).unwrap_or_else(|e| die(&format!("png: {e}")));
    wr.finish().unwrap_or_else(|e| die(&format!("png: {e}")));
    out.flush().ok();
}
