// Делает снимки экрана для лендинга (web/img/step-1..3.png) на эмуляции iPhone.
// Запуск при работающем сервере и настоящих данных:  node scripts/make-screenshots.js
// Нужны Node.js, пакет playwright и psql (правильные ответы карточек берём из базы).
const { chromium, devices } = require('playwright');
const { execSync } = require('child_process');
const path = require('path');
const BASE = process.env.BASE || 'http://localhost:8080';
const DB = process.env.DATABASE_URL || 'postgres://postgres:postgres@localhost:5432/history';
const OUT = path.join(__dirname, '..', 'web', 'img');
const sql = (q) => execSync(`psql -tA "${DB}" -c "${q}"`).toString().trim();
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

(async () => {
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ ...devices['iPhone 13'], deviceScaleFactor: 2, locale: 'ru-RU' });
  const page = await ctx.newPage();
  await page.goto(BASE + '/games.html');
  await page.fill('#name', 'Асель');

  // Лента: шесть верных ответов подряд, чтобы на снимках было комбо ×2
  await page.goto(BASE + '/feed.html');
  const answerRight = async () => {
    await page.waitForSelector('.opt:not([disabled])');
    const id = await page.evaluate(() => current.id);
    await page.click(`.opt >> nth=${sql(`SELECT correct FROM feed_cards WHERE id='${id}'`)}`);
    await page.waitForSelector('.hint');
  };
  for (let i = 0; i < 5; i++) {
    await answerRight(); await sleep(2800);
    await page.mouse.wheel(0, 200); await sleep(700);
  }
  await page.waitForSelector('.opt:not([disabled])');
  await page.screenshot({ path: path.join(OUT, 'step-1.png') });
  await answerRight(); await sleep(350);
  await page.screenshot({ path: path.join(OUT, 'step-2.png') });

  // Дата дня: две попытки мимо и верная
  await page.goto(BASE + '/daily.html');
  await page.waitForSelector('#year');
  await page.fill('#year', '1700'); await page.click('form button'); await sleep(500);
  const eventId = sql('SELECT event_id FROM daily_games ORDER BY day DESC LIMIT 1');
  const year = JSON.parse(require('fs').readFileSync(path.join(__dirname, '..', 'data', 'events.json'))).find((e) => e.id === eventId).year;
  await page.fill('#year', String(year + 7)); await page.click('form button'); await sleep(500);
  await page.fill('#year', String(year)); await page.click('form button'); await sleep(700);
  await page.screenshot({ path: path.join(OUT, 'step-3.png') });
  await browser.close();
  console.log('Готово: web/img/step-1.png, step-2.png, step-3.png');
})();
