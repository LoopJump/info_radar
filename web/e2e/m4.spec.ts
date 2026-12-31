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

test('M4 每日交付：今日雷达、Top 10/简报、版本历史与移动端', async ({ page }) => {
  test.setTimeout(300_000);
  await page.goto('/');
  await page.getByLabel('管理员口令').fill(password());
  await page.getByRole('button', { name: /进入工作区/ }).click();
  await expect(page.getByRole('heading', { name: '今日雷达' })).toBeVisible();
  await expect(page.getByRole('heading', { name: '今日概览' })).toBeVisible();
  await expect(page.getByText('今日新增', { exact: true })).toBeVisible();

  const overview = page.locator('.panel').filter({ hasText: '今日概览' }).first();

  const topResp = page.waitForResponse((r) =>
    r.url().endsWith('/api/v1/runs') && r.request().method() === 'POST' && r.status() === 202);
  await page.getByRole('button', { name: '生成全局 Top 10' }).click();
  await expect(page.getByText('Top 10任务已加入队列，完成后点击刷新')).toBeVisible();
  const topRunId = (await (await topResp).json()).run_id as string;
  await expect.poll(async () => (await apiGet(page, '/api/v1/runs/' + topRunId)).status, {
    timeout: 180_000, intervals: [2000, 3000, 5000],
  }).toMatch(/succeeded|partial/);

  const homeResp = page.waitForResponse((r) => r.url().endsWith('/api/v1/home') && r.status() === 200);
  await overview.getByRole('button', { name: '刷新' }).click();
  await homeResp;
  const topPanel = page.locator('.home-deliveries .panel').filter({ hasText: '全局 Top 10' }).first();
  await expect(topPanel).toContainText(/v\d+/);
  await expect(topPanel).toContainText(/已发布|部分发布/);

  const briefResp = page.waitForResponse((r) =>
    r.url().endsWith('/api/v1/runs') && r.request().method() === 'POST' && r.status() === 202);
  await page.getByRole('button', { name: '生成全局简报' }).click();
  await expect(page.getByText('简报任务已加入队列，完成后点击刷新')).toBeVisible();
  const briefRunId = (await (await briefResp).json()).run_id as string;
  await expect.poll(async () => (await apiGet(page, '/api/v1/runs/' + briefRunId)).status, {
    timeout: 180_000, intervals: [2000, 3000, 5000],
  }).toMatch(/succeeded|partial/);

  const homeResp2 = page.waitForResponse((r) => r.url().endsWith('/api/v1/home') && r.status() === 200);
  await overview.getByRole('button', { name: '刷新' }).click();
  await homeResp2;
  const briefPanel = page.locator('.home-deliveries .panel').filter({ hasText: '全局简报' }).first();
  await expect(briefPanel).toContainText(/v\d+/);
  await expect(briefPanel).toContainText(/已发布|部分发布/);

  const archive = page.locator('.panel').filter({ hasText: '版次与版本历史' }).last();
  const listResp = page.waitForResponse((r) =>
    r.url().includes('/api/v1/editions?') && r.status() === 200);
  await archive.getByLabel('交付类型').selectOption('top10');
  await listResp;
  await expect(archive.locator('tbody tr').first()).toBeVisible();
  await archive.getByRole('button', { name: '查看' }).first().click();
  await expect(archive).toContainText(/v\d+/);
  await expect(archive).toContainText(/Top 10/);
  if (await archive.locator('.edition-items .article-title').count()) {
    await archive.locator('.edition-items .article-title').first().click();
    await expect(page.getByRole('heading', { name: '文章详情' })).toBeVisible();
    await page.locator('.title-row').filter({ hasText: '文章详情' }).getByRole('button', { name: '关闭' }).click();
  }

  const topics = await apiGet(page, '/api/v1/topics');
  if (topics.items.length) {
    const topicId = topics.items[0].id as string;
    const topicResp = page.waitForResponse((r) =>
      r.url().includes('/api/v1/editions?') && r.url().includes('topic_id=' + topicId) && r.status() === 200);
    await archive.getByLabel('交付范围').selectOption(topicId);
    await topicResp;
    await expect(archive.getByLabel('交付范围')).toHaveValue(topicId);
  }

  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);
  await page.getByRole('button', { name: '展开导航' }).click();
  await page.locator('aside').getByRole('button', { name: /今日雷达/ }).click();
  await expect(page.getByRole('heading', { name: '今日雷达' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);

  await page.getByRole('button', { name: '退出' }).click();
  await expect(page.getByLabel('管理员口令')).toBeVisible();
});
