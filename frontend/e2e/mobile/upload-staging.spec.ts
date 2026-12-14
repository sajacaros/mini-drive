// spec: 휴대폰에서 파일을 여러 번 나눠 골라 한꺼번에 올린다(업로드 담기 창) + 업로드 중복 판정.
// seed: 이 파일 안에서 API 로 직접 올리고 지운다(layout.spec.ts 와 같은 방식).

import { test, expect, type Page, type Request } from "@playwright/test";
import { randomBytes } from "node:crypto";

/**
 * 1) 휴대폰 파일 선택창은 한 번 누르면 그 파일 하나만 돌려주고 닫힌다. 예전엔 고르자마자
 *    업로드가 시작돼 여러 개를 함께 올릴 수 없었다. 이제는 담기 창에 모았다가 한 번에 보낸다.
 *
 * 2) 같은 폴더·같은 이름이면:
 *    - 내용까지 같으면 보내지 않고 올린 것처럼 끝낸다(새 버전도 안 생긴다).
 *    - 내용이 다르면 묻는다 — 기본은 새 버전, 새 이름·건너뛰기도 고를 수 있다.
 *    해시는 클라이언트(crypto.subtle, 8 MiB 조각)와 서버가 같은 정의로 계산해야 "같음"이 나온다.
 *    9 MiB 파일로 조각 두 개짜리 경로까지 맞춰 본다.
 */

interface Node {
  id: number;
  name: string;
  current_version: number;
}

/** 브라우저 안의 토큰으로 API 를 부른다. upload 는 base64 내용으로 파일 하나를 올린다. */
async function api<T>(
  page: Page,
  method: string,
  url: string,
  upload?: { name: string; base64: string },
): Promise<T> {
  return page.evaluate(
    async ({ method, url, upload }) => {
      const token = localStorage.getItem("minidrive.access_token");
      let body: FormData | undefined;
      if (upload) {
        const bytes = Uint8Array.from(atob(upload.base64), (c) => c.charCodeAt(0));
        body = new FormData();
        body.append("file", new File([bytes], upload.name));
      }
      const res = await fetch(url, {
        method,
        headers: { Authorization: `Bearer ${token}` },
        body,
      });
      if (!res.ok) throw new Error(`${method} ${url} failed: ${res.status}`);
      return res.status === 204 ? null : await res.json();
    },
    { method, url, upload },
  ) as Promise<T>;
}

async function seed(page: Page, name: string, content: Buffer): Promise<void> {
  await api(page, "POST", "/api/files/upload", { name, base64: content.toString("base64") });
}

async function listByStamp(page: Page, stamp: string): Promise<Node[]> {
  const res = await api<{ items: Node[] }>(page, "GET", "/api/files?page=1&size=100");
  return res.items.filter((f) => f.name.includes(stamp));
}

/** 루트에서 이름에 stamp 가 들어간 파일을 전부 영구 삭제한다(멱등). */
async function purgeByStamp(page: Page, stamp: string): Promise<void> {
  for (const f of await listByStamp(page, stamp)) {
    await api(page, "POST", `/api/files/${f.id}/delete`);
    await api(page, "POST", `/api/files/${f.id}/permanent-delete`);
  }
}

function file(name: string, content: Buffer | string) {
  return {
    name,
    mimeType: "application/octet-stream",
    buffer: typeof content === "string" ? Buffer.from(content) : content,
  };
}

/** 바이트를 실어 보내는 업로드 요청만 센다(판정 요청 upload-check 는 제외). */
function countUploads(page: Page): { paths: string[] } {
  const seen = { paths: [] as string[] };
  page.on("request", (req: Request) => {
    if (req.method() !== "POST" && req.method() !== "PUT") return;
    const p = new URL(req.url()).pathname;
    if (p.endsWith("/upload-check")) return;
    if (/\/api\/files\/(batch|upload|\d+\/upload|uploads)/.test(p)) seen.paths.push(p);
  });
  return seen;
}

async function ready(page: Page): Promise<void> {
  await page.goto("/");
  await expect(page.getByRole("button", { name: "내 계정" })).toBeVisible({ timeout: 20_000 });
}

async function pickFirst(page: Page, files: ReturnType<typeof file>[]) {
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("button", { name: "업로드", exact: true }).click();
  await (await chooser).setFiles(files);
}

test.describe("모바일 업로드 담기", () => {
  test("여러 번 나눠 고른 파일을 한꺼번에 올린다", async ({ page }) => {
    const stamp = `stage-${Date.now()}`;
    const a = `e2e-${stamp}-a.txt`;
    const b = `e2e-${stamp}-b.txt`;
    const c = `e2e-${stamp}-c.txt`;
    await ready(page);
    const uploads = countUploads(page);
    try {
      // 1. 첫 선택: 하나. 바로 올라가지 않고 담기 창이 뜬다.
      await pickFirst(page, [file(a, "a")]);
      const dialog = page.getByRole("dialog");
      await expect(dialog.getByRole("heading", { name: "파일 업로드" })).toBeVisible();

      // 2. "파일 추가"로 두 개 더 담고, 하나는 뺀다.
      const chooser = page.waitForEvent("filechooser");
      await dialog.getByRole("button", { name: "파일 추가" }).click();
      await (await chooser).setFiles([file(b, "b"), file(c, "c")]);
      const rows = dialog.getByTestId("upload-staging-list").getByRole("listitem");
      await expect(rows).toHaveCount(3);
      await dialog.getByRole("button", { name: `${c} 빼기` }).click();
      await expect(rows).toHaveCount(2);
      expect(uploads.paths).toEqual([]);

      // 3. 한꺼번에 올린다 — 배치 요청 하나.
      await dialog.getByTestId("upload-staging-confirm").click();
      await expect(page.getByText("2개 파일을 업로드했습니다.")).toBeVisible({ timeout: 20_000 });
      expect(uploads.paths.filter((p) => p.endsWith("/batch"))).toHaveLength(1);
      expect((await listByStamp(page, stamp)).map((f) => f.name).sort()).toEqual([a, b].sort());
    } finally {
      await purgeByStamp(page, stamp).catch(() => undefined);
    }
  });

  test("같은 내용은 보내지 않고 성공 처리, 다른 내용은 물어서 새 버전·새 이름으로 올린다", async ({
    page,
  }) => {
    const stamp = `dedupe-${Date.now()}`;
    const same = `e2e-${stamp}-same.txt`;
    const big = `e2e-${stamp}-big.bin`; // 9 MiB — 해시 조각 두 개
    const edited = `e2e-${stamp}-edited.txt`; // 같은 크기·다른 내용 → 해시로 가려낸다
    const grown = `e2e-${stamp}-grown.txt`; // 크기부터 다르다 → 해시 없이 differs
    const bigBytes = randomBytes(9 * 1024 * 1024);

    await ready(page);
    try {
      await seed(page, same, Buffer.from("same content"));
      await seed(page, big, bigBytes);
      await seed(page, edited, Buffer.from("version one"));
      await seed(page, grown, Buffer.from("short"));
      await page.reload();
      await expect(page.getByRole("button", { name: "내 계정" })).toBeVisible({ timeout: 20_000 });
      const uploads = countUploads(page);

      await pickFirst(page, [
        file(same, "same content"),
        file(big, bigBytes),
        file(edited, "version two"),
        file(grown, "much longer than before"),
      ]);
      const staging = page.getByRole("dialog");
      await expect(staging.getByText("폴더에 같은 이름 있음 (올릴 때 확인)")).toHaveCount(4);
      await staging.getByTestId("upload-staging-confirm").click();

      // 내용이 다른 둘만 묻는다. 기본은 새 버전.
      const ask = page.getByRole("dialog");
      await expect(ask.getByRole("heading", { name: "같은 이름의 파일이 있습니다" })).toBeVisible({
        timeout: 30_000,
      });
      const rows = ask.getByTestId("upload-conflict-list").getByRole("listitem");
      await expect(rows).toHaveCount(2);
      await expect(ask.getByLabel(`${edited} 처리 방법`)).toHaveValue("version");
      await ask.getByLabel(`${grown} 처리 방법`).selectOption("rename");
      await ask.getByTestId("upload-conflict-confirm").click();

      // edited → v2, grown → "… (1).txt" 새 파일, same·big → 그대로 v1, 전송 없음.
      const renamed = `e2e-${stamp}-grown (1).txt`;
      await expect
        .poll(
          async () =>
            (await listByStamp(page, stamp)).map((f) => `${f.name}@${f.current_version}`).sort(),
          { timeout: 30_000 },
        )
        .toEqual([`${big}@1`, `${edited}@2`, `${grown}@1`, `${renamed}@1`, `${same}@1`].sort());

      // 바이트를 실은 요청은 새 버전 1 + 새 이름 배치 1 뿐이다 — same·big 은 보내지 않았다.
      expect(uploads.paths.filter((p) => /\/\d+\/upload$/.test(p))).toHaveLength(1);
      expect(uploads.paths.filter((p) => p.endsWith("/batch"))).toHaveLength(1);
      expect(uploads.paths).toHaveLength(2);
    } finally {
      await purgeByStamp(page, stamp).catch(() => undefined);
    }
  });

  test("같은 내용 파일 하나만 다시 올리면 아무것도 보내지 않고 완료로 보인다", async ({ page }) => {
    const stamp = `dedupe1-${Date.now()}`;
    const name = `e2e-${stamp}.pdf`;
    const content = randomBytes(300 * 1024);
    await ready(page);
    try {
      await seed(page, name, content);
      await page.reload();
      await expect(page.getByRole("button", { name: "내 계정" })).toBeVisible({ timeout: 20_000 });
      const uploads = countUploads(page);

      await pickFirst(page, [file(name, content)]);
      await page.getByRole("dialog").getByTestId("upload-staging-confirm").click();
      await expect(page.getByText(`${name}: 업로드를 완료했습니다.`)).toBeVisible({
        timeout: 20_000,
      });
      expect(uploads.paths).toEqual([]);
      expect((await listByStamp(page, stamp)).map((f) => f.current_version)).toEqual([1]);
    } finally {
      await purgeByStamp(page, stamp).catch(() => undefined);
    }
  });

  test("묻는 창에서 업로드 취소를 누르면 아무것도 올라가지 않는다", async ({ page }) => {
    const stamp = `dedupe2-${Date.now()}`;
    const name = `e2e-${stamp}.txt`;
    const fresh = `e2e-${stamp}-fresh.txt`;
    await ready(page);
    try {
      await seed(page, name, Buffer.from("old"));
      await page.reload();
      await expect(page.getByRole("button", { name: "내 계정" })).toBeVisible({ timeout: 20_000 });
      const uploads = countUploads(page);

      await pickFirst(page, [file(name, "new!"), file(fresh, "fresh")]);
      await page.getByRole("dialog").getByTestId("upload-staging-confirm").click();
      const ask = page.getByRole("dialog");
      await expect(ask.getByRole("heading", { name: "같은 이름의 파일이 있습니다" })).toBeVisible();
      await ask.getByRole("button", { name: "업로드 취소" }).click();
      await expect(page.getByText("업로드를 취소했습니다.")).toBeVisible();
      expect(uploads.paths).toEqual([]);
      expect((await listByStamp(page, stamp)).map((f) => `${f.name}@${f.current_version}`)).toEqual(
        [`${name}@1`],
      );
    } finally {
      await purgeByStamp(page, stamp).catch(() => undefined);
    }
  });
});
