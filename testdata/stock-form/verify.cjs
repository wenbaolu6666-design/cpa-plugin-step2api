const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const { mkdir } = require('node:fs/promises');
const assert = require('node:assert/strict');
const path = require('node:path');

(async () => {
  const { createServer } = await import('vite');
  const react = (await import('@vitejs/plugin-react')).default;
  const server = await createServer({
    configFile: false, plugins: [react()], logLevel: 'error',
    server: { host: '127.0.0.1', port: 0, watch: null },
  });
  let browser;
  try {
    await server.listen();
    browser = await chromium.launch({ args: ['--no-proxy-server'] });
    const page = await browser.newPage({ viewport: { width: 1280, height: 960 } });
    await page.addInitScript(() => localStorage.setItem('easy-cli-proxy-api.locale', 'zh-CN'));
    await page.goto('http://127.0.0.1:' + server.httpServer.address().port + '/step2api-stock-form/');
    const dialog = page.getByRole('dialog');
    const search = dialog.getByRole('combobox', { name: /playground_web_search/ });
    const task = dialog.getByRole('combobox', { name: /task_thinking/ });
    const temperature = dialog.getByRole('textbox', { name: /playground_temperature/ });
    const description = dialog.getByText(/Playground · 随机性。范围 0–1，默认 1/);
    await description.waitFor();
    assert.match(await dialog.getByText(/新建任务 · 思考模式/).textContent(), /只对 -task 模型生效/);
    assert.equal(await temperature.inputValue(), '0.35');
    assert.equal(await search.locator('option[value="inherit"]').count(), 1);
    assert.equal(await task.locator('option[value="false"]').count(), 1);
    const output = process.env.STEP2API_SCREENSHOTS;
    await mkdir(output, { recursive: true });
    await temperature.scrollIntoViewIfNeeded();
    await page.screenshot({ path: path.join(output, 'playground.png'), animations: 'disabled' });
    await task.scrollIntoViewIfNeeded();
    await page.screenshot({ path: path.join(output, 'task.png'), animations: 'disabled' });
    await temperature.fill('0');
    await search.selectOption('false');
    await task.selectOption('inherit');
    await dialog.getByRole('combobox', { name: /task_effort/ }).selectOption('max');
    await dialog.getByRole('button', { name: '保存', exact: true }).click();
    await page.locator('body[data-saved-config]').waitFor();
    assert.deepEqual(JSON.parse(await page.locator('body').getAttribute('data-saved-config')), {
      playground_temperature: 0, playground_web_search: 'false', task_thinking: 'inherit', task_effort: 'max',
    });
    console.log('PASS: unmodified ECPA v0.3.140 renders the Step2API schema and saves both modes');
  } finally {
    await browser?.close();
    await server.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
