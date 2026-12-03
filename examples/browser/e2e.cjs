// Boots the browser example in headless Chromium, runs a command in its
// shell and prints the console:
//
//	go run ./examples/browser -addr 127.0.0.1:8080 &
//	node examples/browser/e2e.cjs http://127.0.0.1:8080/
const { chromium } = require("playwright");

(async () => {
  const url = process.argv[2] || "http://127.0.0.1:8080/";
  const browser = await chromium.launch();
  const page = await browser.newPage();
  page.on("console", (m) => console.log("page:", m.text()));
  page.on("pageerror", (e) => console.log("page error:", e.message));
  const start = Date.now();
  const lap = (what) => console.log(`${((Date.now() - start) / 1000).toFixed(1)} s: ${what}`);
  await page.goto(url);
  try {
    await page.waitForFunction(() => window.roomette && /base .*# $/.test(window.roomette.text()), null, { timeout: 600000, polling: 500 });
    lap("the shell's prompt");
    await page.evaluate(() => window.roomette.send("uname -m; echo answer=$((6 * 7))\r"));
    await page.waitForFunction(() => window.roomette.text().includes("answer=42"), null, { timeout: 300000, polling: 500 });
    lap("the command's output");
  } finally {
    console.log("---- console ----\n" + (await page.evaluate(() => window.roomette ? window.roomette.text() : "")).slice(-4000));
    console.log("---- status: " + (await page.evaluate(() => document.getElementById("status").textContent)));
    await browser.close();
  }
})().catch((e) => {
  console.error(e.message);
  process.exit(1);
});
