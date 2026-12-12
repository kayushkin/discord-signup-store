// Prints the calendar poster — one server's months, from the service's
// GET /api/guilds/{guildID}/calendar-poster — to a PNG to post in Discord.
//
//   CHROME_PATH=/usr/bin/google-chrome node render-calendar-poster.mjs \
//     --url 'http://127.0.0.1:<port>/api/guilds/<guild id>/calendar-poster?from=2026-12&months=2' \
//     --out calendar.png [--scale 2]
//
// The page is this service's own markup, with event names escaped by its
// templates; it is read from the service on this host, which is the only
// place /api/ answers. The viewport is set to the page's full height before
// the shot, so the fixed paper grain covers all of it once rather than
// repeating as a full-page capture stitches it.
import { chromium } from 'playwright-core';

function argument(name, fallbackValue) {
  const at = process.argv.indexOf(`--${name}`);
  if (at < 0) {
    if (fallbackValue === undefined) throw new Error(`--${name} is required`);
    return fallbackValue;
  }
  return process.argv[at + 1];
}

const address = argument('url');
const out = argument('out');
const scale = Number(argument('scale', '2'));
if (!process.env.CHROME_PATH) throw new Error('CHROME_PATH names the Chrome or Chromium to print with');

const browser = await chromium.launch({ executablePath: process.env.CHROME_PATH });
try {
  const page = await browser.newPage({ viewport: { width: 1200, height: 800 }, deviceScaleFactor: scale });
  const response = await page.goto(address, { waitUntil: 'networkidle' });
  if (!response || !response.ok()) {
    throw new Error(`${address} answered ${response ? response.status() : 'nothing'}`);
  }
  await page.evaluate(() => document.fonts.ready);
  const height = await page.evaluate(() => Math.ceil(document.documentElement.scrollHeight));
  await page.setViewportSize({ width: 1200, height });
  await page.screenshot({ path: out, clip: { x: 0, y: 0, width: 1200, height } });
  console.log(`${out}: 1200×${height} at ${scale}×`);
} finally {
  await browser.close();
}
