// spec: 휴대폰에서 파일을 여러 번 나눠 골라 한꺼번에 올린다(업로드 담기 창).
// seed: 이 파일 안에서 API 로 직접 올리고 지운다(layout.spec.ts 와 같은 방식).

import { test, expect, type Page } from "@playwright/test";

/**
 * 휴대폰 파일 선택창은 한 번 누르면 그 파일 하나만 돌려주고 닫힌다. 예전엔 고르자마자
 * 업로드가 시작돼 여러 개를 함께 올릴 수 없었다. 이제는 담기 창에 모았다가 "N개 업로드"로
 * 한 번에 보낸다.
 *
 * 같은 이름이 폴더에 이미 있으면 서버가 409 로 거절하는데, 휴대폰에선 바이트를 다 보낸 뒤
 * (5MB 에 15초 남짓) 실패를 알게 됐다. 담기 단계에서 미리 표시하고 새 이름을 고를 수 있는지도
 * 함께 지킨다.
 */

/** 브라우저 안의 토큰으로 API 를 부른다. 본문 있는 호출은 텍스트 파일 업로드뿐이다. */
async function api<T>(
  page: Page,
  method: string,
  url: string,
  upload?: { name: string; text: string },
): Promise<T> {
  return page.evaluate(
    async ({ method, url, upload }) => {
      const token = localStorage.getItem("minidrive.access_token");
      let body: FormData | undefined;
      if (upload) {
        body = new FormData();
        body.append("file", new File([upload.text], upload.name, { type: "text/plain" }));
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

async function uploadText(page: Page, name: string, text: string): Promise<void> {
  await api(page, "POST", "/api/files/upload", { name, text });
}

/** 루트에서 이름에 stamp 가 들어간 파일을 전부 영구 삭제한다(멱등). */
async function purgeByStamp(page: Page, stamp: string): Promise<string[]> {
  const res = await api<{ items: { id: number; name: string }[] }>(
    page,
    "GET",
    "/api/files?page=1&size=100",
  );
  const mine = res.items.filter((f) => f.name.includes(stamp));
  for (const f of mine) {
    await api(page, "POST", `/api/files/${f.id}/delete`);
    await api(page, "POST", `/api/files/${f.id}/permanent-delete`);
  }
  return mine.map((f) => f.name);
}

function txt(name: string, text: string) {
  return { name, mimeType: "text/plain", buffer: Buffer.from(text) };
}

test.describe("모바일 업로드 담기", () => {
  test("여러 번 나눠 고른 파일을 한꺼번에 올리고, 같은 이름은 미리 알려 새 이름으로 바꾼다", async ({
    page,
  }) => {
    const stamp = `stage-${Date.now()}`;
    const dupName = `e2e-${stamp}-dup.txt`;
    const otherName = `e2e-${stamp}-b.txt`;
    const droppedName = `e2e-${stamp}-c.txt`;

    await page.goto("/");
    await expect(page.getByRole("button", { name: "내 계정" })).toBeVisible({
      timeout: 20_000,
    });

    try {
      // 0. 같은 이름의 파일을 미리 둔다 — 오늘 개발 서버에서 난 상황 그대로다.
      await uploadText(page, dupName, "already here");
      await page.reload();
      await expect(page.getByText(dupName).first()).toBeVisible();

      let uploadRequests = 0;
      page.on("request", (req) => {
        if (req.method() !== "POST") return;
        const p = new URL(req.url()).pathname;
        if (p.endsWith("/api/files/batch") || p.endsWith("/api/files/upload")) uploadRequests += 1;
      });

      // 1. 첫 번째 선택: 파일 하나. 바로 올라가지 않고 담기 창이 뜬다.
      let chooser = page.waitForEvent("filechooser");
      await page.getByRole("button", { name: "업로드", exact: true }).click();
      await (await chooser).setFiles(txt(dupName, "new content"));
      const dialog = page.getByRole("dialog");
      await expect(dialog.getByRole("heading", { name: "파일 업로드" })).toBeVisible();
      await expect(dialog.getByText(dupName)).toBeVisible();
      // 같은 이름이 있다고 미리 알린다.
      await expect(dialog.getByText("같은 이름 있음")).toBeVisible();

      // 2. "파일 추가"로 선택창을 다시 열어 두 개를 더 담는다.
      chooser = page.waitForEvent("filechooser");
      await dialog.getByRole("button", { name: "파일 추가" }).click();
      await (await chooser).setFiles([txt(otherName, "b"), txt(droppedName, "c")]);
      await expect(dialog.getByTestId("upload-staging-list").getByRole("listitem")).toHaveCount(3);

      // 3. 하나는 뺀다.
      await dialog.getByRole("button", { name: `${droppedName} 빼기` }).click();
      await expect(dialog.getByTestId("upload-staging-list").getByRole("listitem")).toHaveCount(2);

      // 4. 겹치는 이름은 새 이름으로 바꾼다.
      await dialog.getByRole("button", { name: "새 이름으로", exact: true }).click();
      const renamed = `e2e-${stamp}-dup (1).txt`;
      await expect(dialog.getByText(renamed)).toBeVisible();
      await expect(dialog.getByText("같은 이름 있음")).toHaveCount(0);

      // 여기까지 업로드 요청은 하나도 나가지 않았다.
      expect(uploadRequests).toBe(0);

      // 5. 한꺼번에 올린다 — 요청 하나, 둘 다 성공.
      await dialog.getByTestId("upload-staging-confirm").click();
      await expect(page.getByText("2개 파일을 업로드했습니다.")).toBeVisible({
        timeout: 20_000,
      });
      expect(uploadRequests).toBe(1);

      const names = await purgeByStamp(page, stamp);
      expect(names.sort()).toEqual([dupName, renamed, otherName].sort());
    } finally {
      await purgeByStamp(page, stamp).catch(() => undefined);
    }
  });
});
