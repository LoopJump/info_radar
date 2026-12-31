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

async function apiGet(page: any, p: string) {
  const res = await page.request.get(baseURL + p);
  expect(res.ok()).toBeTruthy();
  return res.json();
}

test('M3 个性化阅读：视图、评分解释、反馈、深度分析、偏好与检索', async ({ page }) => {
  test.setTimeout(300_000);
  const topicName = `M3 E2E ${Date.now()}`;
  await page.goto('/');
  await page.getByLabel('管理员口令').fill(password());
  await page.getByRole('button', { name: /进入工作区/ }).click();
  await expect(page.getByRole('button', { name: /新建主题/ })).toBeVisible();

  await page.getByRole('button', { name: /新建主题/ }).click();
  await page.getByLabel('主题名称').fill(topicName);
  await page.getByLabel('兴趣描述').fill('数据库存储引擎、PostgreSQL 与查询优化研究');
  await page.getByLabel('关注方向').fill('数据库\nPostgreSQL\n存储引擎');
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
  await page.getByRole('button', { name: '确认订阅并采集' }).click();
  await expect(page.getByText('订阅已保存，采集任务已加入队列')).toBeVisible();
  await expect.poll(async () => {
    const runs = await apiGet(page, '/api/v1/runs');
    const run = runs.items.find((item: any) => item.topic_id === topicId && item.kind === 'subscription');
    return run?.status;
  }, { timeout: 180_000, intervals: [2000, 3000, 5000] }).toBe('succeeded');

  const feedResponse = page.waitForResponse((response) =>
    response.url().includes('/api/v1/feed') && response.url().includes(`topic_id=${topicId}`) && response.status() === 200);
  await page.locator('aside .nav').filter({ hasText: topicName }).click();
  await feedResponse;
  await expect(page.locator('.card').first()).toBeVisible();
  const title = (await page.locator('.card').first().locator('.article-title').innerText()).trim();
  const card = page.locator('.card').filter({ hasText: title }).first();

  await page.getByLabel('视图').selectOption('list');
  await expect(page.locator('.feed.list')).toBeVisible();
  await page.getByLabel('视图').selectOption('cards');
  await expect(page.locator('.feed.cards')).toBeVisible();

  await card.locator('.article-title').click();
  const expanded = card.locator('.expanded');
  await expect(expanded).toContainText('评分解释');
  await expect(expanded).toContainText('事件关联');
  for (const label of ['相关性', '兴趣', '重要性', '质量', '新颖性', '时效性']) {
    await expect(expanded).toContainText(label);
  }
  await expect(expanded).toContainText('权重版本');

  await card.getByRole('button', { name: '赞', exact: true }).click();
  await expect(card.getByRole('button', { name: '赞', exact: true })).toHaveClass(/selected/);
  await card.getByLabel('点踩原因').selectOption('too_shallow');
  await card.getByRole('button', { name: '踩', exact: true }).click();
  await expect(card.getByRole('button', { name: '踩', exact: true })).toHaveClass(/selected/);
  await expect(card.getByRole('button', { name: '赞', exact: true })).not.toHaveClass(/selected/);
  await card.getByRole('button', { name: '撤销', exact: true }).click();
  await expect(card.getByRole('button', { name: '撤销', exact: true })).toBeDisabled();

  await card.getByRole('button', { name: '深度分析', exact: true }).click();
  await expect(page.getByText('深度分析任务已加入队列')).toBeVisible();
  await expect(page.getByText('深度分析已完成')).toBeVisible({ timeout: 150_000 });
  await expect(card.locator('.expanded')).toContainText('问题背景');
  await expect(card.locator('.expanded')).toContainText('方法');

  await card.getByRole('button', { name: '赞', exact: true }).click();
  await expect(card.getByRole('button', { name: '赞', exact: true })).toHaveClass(/selected/);

  await page.locator('aside').getByRole('button', { name: /搜索/ }).click();
  await expect(page.getByRole('heading', { name: '历史搜索与组合过滤' })).toBeVisible();
  await page.getByLabel('搜索关键词').fill(title.slice(0, 12));
  await page.getByLabel('搜索点赞').selectOption('true');
  await page.locator('.content').getByRole('button', { name: '搜索', exact: true }).click();
  await expect(page.locator('.card').filter({ hasText: title }).first()).toBeVisible();
  await page.getByRole('button', { name: '清空条件' }).click();
  await expect(page.getByLabel('搜索点赞')).toHaveValue('');
  await expect(page.locator('.card').first()).toBeVisible();

  await page.locator('aside').getByRole('button', { name: /兴趣偏好/ }).click();
  await expect(page.getByRole('heading', { name: '兴趣画像' })).toBeVisible();
  await page.getByLabel('画像范围').selectOption(topicId);
  await expect(page.getByRole('heading', { name: '当前生效' })).toBeVisible();
  await page.getByLabel('标签偏好').fill('paper=80');
  await page.getByRole('button', { name: '保存显式偏好' }).click();
  await expect(page.getByText('显式偏好已保存，排序已重算')).toBeVisible();
  await expect(page.locator('table')).toContainText('显式 v1');
  await page.getByRole('button', { name: '重置显式层' }).click();
  await expect(page.getByText('显式偏好层已重置')).toBeVisible();
  await expect(page.getByLabel('标签偏好')).toHaveValue('');
  const explicitRow = page.locator('tbody tr').filter({ hasText: '显式 v1' }).first();
  await explicitRow.getByRole('button', { name: '回滚' }).click();
  await expect(page.getByText('已回滚到历史画像版本')).toBeVisible();
  await expect(page.getByLabel('标签偏好')).toHaveValue('paper=80');

  const feedAgain = page.waitForResponse((response) =>
    response.url().includes('/api/v1/feed') && response.url().includes(`topic_id=${topicId}`) && response.status() === 200);
  await page.locator('aside .nav').filter({ hasText: topicName }).click();
  await feedAgain;
  await page.getByLabel('视图').selectOption('reader');
  await expect(page.locator('.reader-layout')).toBeVisible();
  await page.locator('.reader-list .card').filter({ hasText: title }).first().locator('.article-title').click();
  const detail = page.locator('.reader-detail');
  await expect(detail).toContainText(title);
  await expect(detail).toContainText('评分解释');
  await expect(detail).toContainText('事件关联');
  await expect(detail).toContainText('深度分析');

  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);
  await page.getByLabel('视图').selectOption('cards');
  await expect(page.locator('.feed.cards')).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);
  await page.getByRole('button', { name: '展开导航' }).click();
  await page.locator('aside').getByRole('button', { name: /兴趣偏好/ }).click();
  await expect(page.getByRole('heading', { name: '兴趣画像' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)).toBe(false);

  await page.getByRole('button', { name: '退出' }).click();
  await expect(page.getByLabel('管理员口令')).toBeVisible();
});
