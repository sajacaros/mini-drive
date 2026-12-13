// spec: spec/beemate.md — 브라우저끼리 보내고 받기, 실시간 기기 목록, 드라이브 BeeMate 폴더.

import { readFileSync } from "node:fs";

import { test, expect, type Browser, type Page } from "@playwright/test";

/**
 * 로그인 상태(storageState)에서 BeeMate 기기 이름표(client_id)만 뺀다. 받기는 로그인한 모든 화면에서 돌아서
 * 로그인 셋업 때 만든 client_id 가 storageState 에 함께 저장된다 — 그대로 쓰면 두 컨텍스트가 같은 기기가 된다.
 */
function loginWithoutDevice() {
  const state = JSON.parse(readFileSync("e2e/.auth/admin.json", "utf8")) as {
    cookies: unknown[];
    origins: { origin: string; localStorage: { name: string; value: string }[] }[];
  };
  for (const o of state.origins) o.localStorage = o.localStorage.filter((kv) => kv.name !== "beemate.clientId");
  return state;
}

/**
 * 같은 계정의 브라우저 두 개(= PC 두 대). 컨텍스트마다 client_id 를 새로 만들므로 서로 다른 기기로 등록된다.
 */
async function openPc(browser: Browser, name: string): Promise<Page> {
  const ctx = await browser.newContext({ storageState: loginWithoutDevice() as never });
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

  test("BeeMate 화면이 아니어도 로그인만 되어 있으면 보낼 곳에 보이고 받는다", async ({ browser }) => {
    const stamp = Date.now();
    const pcA = await openPc(browser, `PC-A-${stamp}`);
    const pcB = await openPc(browser, `PC-B-${stamp}`);

    // B 는 드라이브 파일 목록으로 간다 — BeeMate 화면을 떠나도 접속 중으로 남는다
    await pcB.goto("/");
    const online = pcA.getByRole("radiogroup", { name: "접속 중인 기기" });
    const toB = online.getByRole("radio", { name: new RegExp(`PC-B-${stamp}`) });
    await expect(toB).toBeVisible({ timeout: 10_000 });

    const fileName = `beemate-anywhere-${stamp}.txt`;
    await pcA.getByTestId("beemate-send-input").setInputFiles({
      name: fileName,
      mimeType: "text/plain",
      buffer: Buffer.from(`hello anywhere ${stamp}`),
    });
    await toB.click();
    const download = pcB.waitForEvent("download");
    await pcA.getByRole("button", { name: new RegExp(`→ PC-B-${stamp} 로 보내기`) }).click();

    // B 는 파일 목록에 있는 채로 받는다 — 다운로드와 토스트
    expect((await download).suggestedFilename()).toBe(fileName);
    await expect(pcB.getByText(new RegExp(`BeeMate — "${fileName}" 받음`))).toBeVisible({ timeout: 15_000 });

    // BeeMate 화면으로 오면 받은 항목에 남아 있다(같은 탭 상태)
    await pcB.getByRole("link", { name: "BeeMate" }).first().click();
    await expect(pcB.locator("li", { hasText: fileName })).toContainText("저장됨");

    await pcA.context().close();
    await pcB.context().close();
  });

  test("사진도 다른 파일처럼 다운로드 폴더에 저장된다", async ({ browser }) => {
    const stamp = Date.now();
    const pcA = await openPc(browser, `PC-A-${stamp}`);
    const pcB = await openPc(browser, `PC-B-${stamp}`);

    // 1x1 PNG
    const png = Buffer.from(
      "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
      "base64",
    );
    const fileName = `beemate-photo-${stamp}.png`;
    const online = pcA.getByRole("radiogroup", { name: "접속 중인 기기" });
    const toB = online.getByRole("radio", { name: new RegExp(`PC-B-${stamp}`) });
    await expect(toB).toBeVisible({ timeout: 10_000 });
    await pcA.getByTestId("beemate-send-input").setInputFiles({ name: fileName, mimeType: "image/png", buffer: png });
    await toB.click();
    const download = pcB.waitForEvent("download");
    await pcA.getByRole("button", { name: new RegExp(`→ PC-B-${stamp} 로 보내기`) }).click();

    expect((await download).suggestedFilename()).toBe(fileName);
    await expect(pcB.locator("li", { hasText: fileName })).toContainText("저장됨 · 다운로드 폴더", { timeout: 15_000 });

    await pcA.context().close();
    await pcB.context().close();
  });
});
