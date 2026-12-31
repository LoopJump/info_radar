import { test, expect } from '@playwright/test';
import { readFileSync, existsSync } from 'node:fs';
import path from 'node:path';

const baseURL = process.env.E2E_BASE_URL || 'http://127.0.0.1:8080';

function password(): string {
  if (process.env.E2E_PASSWORD) return process.env.E2E_PASSWORD;
  const candidates = [
    process.env.E2E_PASSWORD_FILE,
    path.resolve(process.cwd(), '../.local/admin-password'),
    path.resolve(process.cwd(), '.local/admin-password'),
  ].filter(Boolean) as string[];
  for (const file of candidates) {
    if (existsSync(file)) return readFileSync(file, 'utf8').trim();
  }
  throw new Error('Set E2E_PASSWORD or E2E_PASSWORD_FILE');
}

async function apiGet(page: any, p: string) {
  const res = await page.request.get(baseURL + p);
  expect(res.ok()).toBeTruthy();
  return res.json();
}

test('M5 运行与恢复：运行中心、开发者模式、Provider、配置迁移、用量与移动端', async ({ page }) => {
  test.setTimeout(300_000);
  const pw = password();
  await page.goto('/');
  await page.getByLabel('管理员口令').fill(pw);
  await page.getByRole('button', { name: /进入工作区/ }).click();
  await expect(page.getByRole('button', { name: /新建主题/ })).toBeVisible();

  const subRuns = await apiGet(page, '/api/v1/runs?kind=subscription&limit=5');
  let hasDiagnosticsRun = false;
  let fallbackStep: any = null;
  for (const run of subRuns.items) {
    const detail = await apiGet(page, '/api/v1/runs/' + run.id);
    if (detail.steps?.some((st: any) => st.diagnostics_available)) {
      hasDiagnosticsRun = true;
      break;
    }
    if (!fallbackStep) fallbackStep = detail.steps?.find((st: any) => st.source_id) || null;
  }
  if (!hasDiagnosticsRun && fallbackStep) {
    const session = await apiGet(page, '/api/v1/session');
    const prep = await page.request.post(baseURL + '/api/v1/steps/' + fallbackStep.id + '/replay', {
      headers: { 'X-CSRF-Token': session.csrf_token, Origin: new URL(baseURL).origin, 'Idempotency-Key': 'm5-e2e-prep-' + Date.now() },
      data: { confirm: true },
    });
    expect(prep.status()).toBe(202);
    const prepBody = await prep.json();
    await expect.poll(async () => (await apiGet(page, '/api/v1/runs/' + prepBody.run_id)).status, {
      timeout: 120_000, intervals: [1000, 2000, 3000],
    }).toBe('succeeded');
  }

  const providersBefore = await apiGet(page, '/api/v1/providers');
  const deepseekBefore = providersBefore.items.find((p: any) => p.id === 'deepseek');
  expect(deepseekBefore).toBeTruthy();
  const initialLabel = deepseekBefore.label as string;

  await page.getByRole('button', { name: /主题与设置/ }).click();
  await expect(page.getByRole('heading', { name: '模型与搜索服务' })).toBeVisible();

  const configPanel = page.locator('.panel').filter({ hasText: '配置导入导出' }).first();
  const exportResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/config/export') && r.status() === 200);
  await configPanel.getByRole('button', { name: '导出配置' }).click();
  await exportResp;
  await expect(configPanel.getByLabel('导出配置内容')).not.toHaveValue('');
  await configPanel.getByRole('button', { name: '将导出内容填入导入框' }).click();
  const previewResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/config/import/preview') && r.status() === 200);
  await configPanel.getByRole('button', { name: '预览导入' }).click();
  await previewResp;
  await expect(configPanel).toContainText('导入预览');
  await expect(configPanel).toContainText('可提交');
  const commitResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/config/import/commit') && r.status() === 200);
  await configPanel.getByRole('button', { name: '确认导入' }).click();
  await commitResp;
  await expect(page.getByText('配置导入已应用并记录变更')).toBeVisible();

  const card = page.locator('details.provider-card').filter({ hasText: 'deepseek' }).first();
  await card.locator('summary').click();
  await expect(card.getByLabel('deepseek 模型')).toBeVisible();
  await card.getByLabel('deepseek 显示名').fill(initialLabel + ' M5 E2E');
  const saveResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/providers/deepseek') && r.request().method() === 'PUT' && r.status() === 200);
  await card.getByRole('button', { name: '保存 Provider' }).click();
  await saveResp;
  await expect(page.getByText('Provider 已保存，变更已记录')).toBeVisible();
  const cardAfterSave = page.locator('details.provider-card').filter({ hasText: 'deepseek' }).first();
  await cardAfterSave.locator('summary').click();
  const testResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/providers/deepseek/test') && r.request().method() === 'POST' && r.status() === 200);
  await cardAfterSave.getByRole('button', { name: '测试连接' }).click();
  await testResp;
  await expect(page.getByText(/连接测试成功/)).toBeVisible();

  await page.getByRole('button', { name: /运行中心/ }).click();
  await expect(page.getByRole('heading', { name: '任务记录' })).toBeVisible();
  await expect(page.getByRole('heading', { name: '变更记录' })).toBeVisible();

  const providerChange = page.locator('.change-item').filter({ has: page.locator('strong', { hasText: /^provider\/deepseek$/ }) }).filter({ hasNotText: '回滚自' }).first();
  await expect(providerChange).toBeVisible();
  const rollbackProviderResp = page.waitForResponse((r) => r.url().includes('/api/v1/changes/') && r.url().endsWith('/rollback') && r.status() === 200);
  await providerChange.getByRole('button', { name: '回滚' }).click();
  await rollbackProviderResp;
  await expect(page.getByText('变更已回滚，并记录为新的变更版本')).toBeVisible();
  await expect.poll(async () => {
    const d = await apiGet(page, '/api/v1/providers');
    return d.items.find((p: any) => p.id === 'deepseek')?.label;
  }).toBe(initialLabel);

  const configChange = page.locator('.change-item').filter({ has: page.locator('strong', { hasText: /^config$/ }) }).filter({ hasNotText: '回滚自' }).first();
  await expect(configChange).toBeVisible();
  const rollbackConfigResp = page.waitForResponse((r) => r.url().includes('/api/v1/changes/') && r.url().endsWith('/rollback') && r.status() === 200);
  await configChange.getByRole('button', { name: '回滚' }).click();
  await rollbackConfigResp;

  const kindFilterResp = page.waitForResponse((r) => r.url().includes('/api/v1/runs?kind=subscription') && r.status() === 200);
  await page.getByLabel('任务类型筛选').selectOption('subscription');
  await kindFilterResp;
  await expect(page.locator('.panel').filter({ hasText: '任务记录' }).first().locator('tbody tr').first()).toBeVisible();
  await page.getByLabel('任务类型筛选').selectOption('');

  const runResp = page.waitForResponse((r) => /\/api\/v1\/runs\/[0-9a-f-]{36}$/.test(new URL(r.url()).pathname) && r.status() === 200);
  await page.locator('.panel').filter({ hasText: '任务记录' }).first().locator('tbody tr').first().getByRole('button', { name: '详情' }).click();
  await runResp;
  await expect(page.getByRole('heading', { name: '执行步骤' })).toBeVisible();
  const stepPanel = page.locator('.step-row').first();
  await expect(stepPanel).toBeVisible();
  const diagGateResp = page.waitForResponse((r) => r.url().includes('/api/v1/steps/') && r.url().endsWith('/diagnostics') && r.status() === 403);
  await stepPanel.getByRole('button', { name: '查看诊断' }).click();
  await diagGateResp;
  await expect(page.getByText(/请先验证口令开启开发者模式/).first()).toBeVisible();

  await page.getByRole('button', { name: '开启开发者模式' }).click();
  await page.getByLabel('开发者模式口令').fill(pw);
  const devResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/developer/session') && r.request().method() === 'POST' && r.status() === 200);
  await page.getByRole('button', { name: '验证并开启' }).click();
  await devResp;
  await expect(page.getByText('开发者模式已开启，15 分钟内有效')).toBeVisible();
  await expect(page.getByText('开发者模式生效中')).toBeVisible();
  const diagResp = page.waitForResponse((r) => r.url().includes('/api/v1/steps/') && r.url().endsWith('/diagnostics') && r.status() === 200);
  await stepPanel.getByRole('button', { name: '查看诊断' }).click();
  await diagResp;
  await expect(page.getByRole('heading', { name: '脱敏诊断' })).toBeVisible();
  await expect(page.getByLabel('诊断摘要')).toContainText('connector');
  await page.getByRole('button', { name: '关闭诊断' }).click();

  await stepPanel.getByRole('button', { name: '单步重跑' }).click();
  await expect(page.getByText(/单步重跑会重新抓取该来源/)).toBeVisible();
  const replayResp = page.waitForResponse((r) => r.url().includes('/api/v1/steps/') && r.url().endsWith('/replay') && r.status() === 202);
  await page.getByRole('button', { name: '确认重跑' }).click();
  const replayBody = await (await replayResp).json();
  await expect(page.getByText('单步重跑任务已加入队列，可能产生模型调用费用')).toBeVisible();
  await expect.poll(async () => (await apiGet(page, '/api/v1/runs/' + replayBody.run_id)).status, {
    timeout: 120_000, intervals: [1000, 2000, 3000],
  }).toBe('succeeded');
  const replayRun = await apiGet(page, '/api/v1/runs/' + replayBody.run_id);
  expect(replayRun.trigger).toBe('replay');
  expect(replayRun.parent_id).toBeTruthy();

  const disableResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/developer/session') && r.request().method() === 'DELETE' && r.status() === 200);
  await page.getByRole('button', { name: '关闭开发者模式' }).click();
  await disableResp;
  await expect(page.getByRole('button', { name: '开启开发者模式' })).toBeVisible();

  const usageResp = page.waitForResponse((r) => r.url().includes('/api/v1/usage') && r.status() === 200);
  await page.getByRole('button', { name: /模型用量/ }).click();
  await usageResp;
  await expect(page.getByRole('heading', { name: /DeepSeek 调用用量/ })).toBeVisible();
  await expect(page.locator('.home-stats')).toBeVisible();
  await page.getByLabel('用量 Provider').selectOption('deepseek');
  await page.getByLabel('用量任务').selectOption('relevance');
  const filteredUsage = page.waitForResponse((r) => r.url().includes('/api/v1/usage?') && r.url().includes('provider=deepseek') && r.url().includes('task=relevance') && r.status() === 200);
  await page.getByRole('button', { name: '应用筛选' }).click();
  await filteredUsage;
  await expect(page.getByRole('heading', { name: '按日与任务分组' })).toBeVisible();
  await expect(page.locator('.usage-row').first()).toBeVisible();

  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);
  await page.getByRole('button', { name: '展开导航' }).click();
  await page.locator('aside').getByRole('button', { name: /运行中心/ }).click();
  await expect(page.getByRole('heading', { name: '任务记录' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);
  await page.getByRole('button', { name: '展开导航' }).click();
  await page.locator('aside').getByRole('button', { name: /主题与设置/ }).click();
  await expect(page.getByRole('heading', { name: '配置导入导出' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);

  await page.getByRole('button', { name: '退出' }).click();
  await expect(page.getByLabel('管理员口令')).toBeVisible();
});
