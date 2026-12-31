import { test, expect } from '@playwright/test';
import { readFileSync, existsSync } from 'node:fs';
import path from 'node:path';

const baseURL = process.env.E2E_BASE_URL || 'http://127.0.0.1:8080';
const feedURL = process.env.E2E_FEED_URL || 'https://export.arxiv.org/api/query?search_query=cat:cs.DB&start=0&max_results=2&sortBy=submittedDate&sortOrder=descending';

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

async function apiGet(page: any, path: string) {
  const res = await page.request.get(baseURL + path);
  expect(res.ok()).toBeTruthy();
  return res.json();
}

function totalCalls(usage: any): number {
  return (usage.groups || []).reduce((sum: number, group: any) => sum + group.calls, 0);
}

test('M1 阅读链路：主题、RSS、真实模型、Feed、持久化与移动端', async ({ page }) => {
  const topicName = `M1 E2E ${Date.now()}`;
  await page.goto('/');
  await page.getByLabel('管理员口令').fill(password());
  await page.getByRole('button', { name: /进入工作区/ }).click();
  await expect(page.getByRole('button', { name: /新建主题/ })).toBeVisible();

  await page.getByRole('button', { name: /新建主题/ }).click();
  await page.getByLabel('主题名称').fill(topicName);
  await page.getByLabel('兴趣描述').fill('数据库存储引擎、PostgreSQL 与查询优化研究');
  await page.getByLabel('关注方向').fill('数据库\nPostgreSQL\n存储引擎');
  await page.getByLabel('排除方向').fill('广告');
  await page.getByLabel('采集周期（分钟）').fill('60');
  await page.getByRole('button', { name: '确认并创建主题' }).click();
  await expect(page.getByRole('heading', { name: '添加 RSS / Atom 来源' })).toBeVisible();

  const topics = await apiGet(page, '/api/v1/topics');
  const topic = topics.items.find((item: any) => item.name === topicName);
  expect(topic).toBeTruthy();
  const topicId = topic.id as string;

  await page.getByLabel('RSS 地址').fill(feedURL);
  await page.getByRole('button', { name: '试采' }).click();
  await expect(page.locator('.preview h3')).toContainText('试采成功', { timeout: 60_000 });
  await page.getByLabel('订阅到主题').selectOption(topicId);
  await page.getByLabel('初次回溯天数').fill('30');
  await page.getByRole('button', { name: '确认订阅并采集' }).click();
  await expect(page.getByText('订阅已保存，采集任务已加入队列')).toBeVisible();

  let firstRunId = '';
  await expect.poll(async () => {
    const runs = await apiGet(page, '/api/v1/runs');
    const run = runs.items.find((item: any) => item.topic_id === topicId && item.kind === 'subscription');
    if (run) firstRunId = run.id;
    return run?.status;
  }, { timeout: 180_000, intervals: [2000, 3000, 5000] }).toBe('succeeded');

  const feedResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/feed') && response.url().includes(`topic_id=${topicId}`) && response.status() === 200);
  await page.locator('aside .nav').filter({ hasText: topicName }).click();
  await feedResponse;
  await expect(page.locator('.card').first()).toBeVisible();
  expect(await page.locator('.card').count()).toBeGreaterThan(0);

  const card = page.locator('.card').first();
  const title = (await card.locator('.article-title').innerText()).trim();
  const saveButton = card.locator('button[aria-label="收藏"]');
  if (await saveButton.count()) {
    await saveButton.click();
  }
  await expect(card.locator('button[aria-label="取消收藏"]')).toBeVisible();
  await card.locator('.article-title').click();
  await expect(card.locator('.meta')).toContainText('已读');

  await page.reload();
  await expect(page.locator('.card').first()).toBeVisible();
  const reloaded = page.locator('.card').filter({ hasText: title }).first();
  await expect(reloaded).toBeVisible();
  await expect(reloaded.locator('.meta')).toContainText('已读');
  await expect(reloaded.locator('button[aria-label="取消收藏"]')).toBeVisible();

  const savedResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/feed') && response.url().includes('saved=true') && response.status() === 200);
  await page.getByRole('button', { name: /我的收藏/ }).click();
  await savedResponse;
  await expect(page.locator('.card').filter({ hasText: title }).first()).toBeVisible();

  const usageResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/usage') && response.status() === 200);
  await page.getByRole('button', { name: /模型用量/ }).click();
  await usageResponse;
  await expect(page.getByRole('heading', { name: /DeepSeek 调用用量/ })).toBeVisible();
  await expect(page.locator('.usage-row').first()).toBeVisible();
  const usageBefore = await apiGet(page, '/api/v1/usage');
  expect(totalCalls(usageBefore)).toBeGreaterThan(0);

  const runsResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/runs') && response.status() === 200);
  await page.getByRole('button', { name: /运行中心/ }).click();
  await runsResponse;
  await expect(page.getByRole('heading', { name: /任务记录/ })).toBeVisible();
  await expect(page.locator('.content')).toContainText('成功');

  const feedBefore = await apiGet(page, `/api/v1/feed?topic_id=${topicId}&limit=100`);
  const callsBefore = totalCalls(await apiGet(page, '/api/v1/usage'));
  const schedulesResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/schedules') && response.status() === 200);
  await page.getByRole('button', { name: /主题与设置/ }).click();
  await schedulesResponse;
  const section = page.locator('.topic-settings').filter({ hasText: topicName });
  await expect(section).toBeVisible();
  await section.getByRole('button', { name: '立即采集' }).click();
  await expect(page.getByText('采集任务已加入队列')).toBeVisible();
  await expect.poll(async () => {
    const runs = await apiGet(page, '/api/v1/runs');
    const run = runs.items.find((item: any) => item.topic_id === topicId && item.kind === 'subscription' && item.id !== firstRunId);
    return run?.status;
  }, { timeout: 120_000, intervals: [1000, 2000] }).toBe('succeeded');
  const feedAfter = await apiGet(page, `/api/v1/feed?topic_id=${topicId}&limit=100`);
  const callsAfter = totalCalls(await apiGet(page, '/api/v1/usage'));
  expect(feedAfter.total).toBe(feedBefore.total);
  expect(callsAfter).toBe(callsBefore);

  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole('button', { name: '展开导航' }).click();
  await expect(page.locator('aside.open')).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);
  const mobileFeedResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/feed') && response.status() === 200);
  await page.locator('aside').getByRole('button', { name: /全部信息/ }).click();
  await mobileFeedResponse;
  await expect(page.locator('.card').first()).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);

  await page.getByRole('button', { name: '退出' }).click();
  await expect(page.getByLabel('管理员口令')).toBeVisible();
});
