// spec: spec/beemate.md — 브라우저끼리 보내고 받기, 실시간 기기 목록, 드라이브 BeeMate 폴더.

import { test, expect, type Browser, type Page } from "@playwright/test";

/**
 * 같은 계정의 브라우저 두 개(= PC 두 대). 컨텍스트가 다르면 localStorage 가 달라 client_id 가 다르므로 서로 다른
 * 기기로 등록된다. storageState(로그인)는 프로젝트 설정의 것을 그대로 쓴다.
 */
async function openPc(browser: Browser, name: string): Promise<Page> {
  const ctx = await browser.newContext({ storageState: "e2e/.auth/admin.json" });
  await ctx.grantPermissions(["clipboard-read", "clipboard-write"]);
  const page = await ctx.newPage();
  await page.goto("/beemate");
  await expect(page.getByText("받을 준비 완료")).toBeVisible({ timeout: 20_000 });
  // 기기 관리에서 이 브라우저 이름을 바꿔 둘을 구분한다
  const mine = page.locator("li", { hasText: "이 브라우저" }).getByTitle("눌러서 이름 바꾸기");
  await mine.click();
  const input = page.locator("li input.input");
  await input.fill(name);
  await input.press("Enter");
  await expect(page.locator("li", { hasText: "이 브라우저" })).toContainText(name);
  return page;
}

test.describe("BeeMate — 브라우저끼리", () => {
  test("접속한 기기가 실시간으로 보이고, 골라서 보내면 받는 쪽에 도착하고 드라이브 BeeMate 폴더에 남는다", async ({
    browser,
  }) => {
    const stamp = Date.now();
    const pcA = await openPc(browser, `PC-A-${stamp}`);
    const pcB = await openPc(browser, `PC-B-${stamp}`);

    // A 의 보낼 곳 "지금 접속 중" 에 B 가 실시간으로 나타난다(devices 신호 — 주기 갱신 30초보다 빨리)
    const online = pcA.getByRole("radiogroup", { name: "접속 중인 기기" });
    await expect(online.getByRole("radio", { name: new RegExp(`PC-B-${stamp}`) })).toBeVisible({
      timeout: 8_000,
    });

    // 파일을 넣고 B 를 골라 보낸다
    const fileName = `beemate-e2e-${stamp}.txt`;
    await pcA.getByTestId("beemate-send-input").setInputFiles({
      name: fileName,
      mimeType: "text/plain",
      buffer: Buffer.from(`hello from A ${stamp}`),
    });
    await online.getByRole("radio", { name: new RegExp(`PC-B-${stamp}`) }).click();
    const download = pcB.waitForEvent("download");
    await pcA.getByRole("button", { name: new RegExp(`→ PC-B-${stamp} 로 보내기`) }).click();
    await expect(pcA.getByText("보냈습니다")).toBeVisible({ timeout: 15_000 });

    // B 가 받는다 — 텍스트 파일이라 다운로드로 저장되고 받은 항목에 "저장됨"
    const d = await download;
    expect(d.suggestedFilename()).toBe(fileName);
    await expect(pcB.locator("li", { hasText: fileName })).toContainText("저장됨", { timeout: 15_000 });

    // 드라이브의 BeeMate 폴더에 파일이 남아 있다
    await pcA.goto("/");
    await pcA.getByRole("row", { name: /^BeeMate/ }).getByRole("button", { name: "BeeMate", exact: true }).dblclick();
    await expect(pcA.getByRole("row", { name: new RegExp(fileName) })).toBeVisible({ timeout: 10_000 });

    // B 를 닫으면 A 의 목록에서 "지금 접속 중" 이 실시간으로 빠진다
    await pcA.goto("/beemate");
    await expect(online.getByRole("radio", { name: new RegExp(`PC-B-${stamp}`) })).toBeVisible({
      timeout: 10_000,
    });
    await pcB.context().close();
    await expect(online.getByRole("radio", { name: new RegExp(`PC-B-${stamp}`) })).toHaveCount(0, {
      timeout: 10_000,
    });
    await pcA.context().close();
  });
});
