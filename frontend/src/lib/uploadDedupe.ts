/**
 * 업로드 중복 판정 — 바이트를 보내기 전에 서버에 물어 항목을 나눈다.
 *
 *   fresh    같은 자리에 아무것도 없다 → 그대로 올린다.
 *   same     같은 이름·같은 내용 → 올리지 않는다. 사용자에겐 올린 것처럼 보인다.
 *   differs  같은 이름·다른 내용 → 사용자에게 묻는다(새 버전 / 새 이름 / 건너뛰기).
 *   blocked  같은 이름의 폴더 등 → 실패로 보고한다.
 *
 * 해시는 서버가 need_hash 라고 한 항목(같은 이름·같은 크기)만 계산한다. 대부분의 파일은 크기만으로
 * 갈리므로 해시를 읽지 않는다. 판정 요청 자체가 실패하면 판정 없이 전부 fresh 로 두고 예전처럼
 * 올린다 — 이 기능은 최적화이고, 충돌은 업로드 자체의 409 가 여전히 막는다.
 */

import { uploadCheck } from "@/api/files";
import type { UploadCheckResult } from "@/api/types";
import { hashFile } from "@/lib/contentHash";
import type { CollectedFile } from "@/lib/fileTree";

const CHECK_BATCH = 1000; // 서버 UploadCheckRequest.items 상한

export interface DiffersEntry {
  entry: CollectedFile;
  fileId: number;
  currentVersion: number;
}

export interface DedupeResult {
  fresh: CollectedFile[];
  same: CollectedFile[];
  differs: DiffersEntry[];
  blocked: { path: string; reason: string }[];
}

async function checkAll(
  parentId: number | null,
  items: { path: string; size: number; content_hash?: string }[],
): Promise<UploadCheckResult[]> {
  const out: UploadCheckResult[] = [];
  for (let i = 0; i < items.length; i += CHECK_BATCH) {
    out.push(...(await uploadCheck(parentId, items.slice(i, i + CHECK_BATCH))));
  }
  return out;
}

export async function classifyUploads(
  entries: CollectedFile[],
  parentId: number | null,
  onHashProgress?: (hashedBytes: number, totalBytes: number) => void,
): Promise<DedupeResult> {
  const result: DedupeResult = { fresh: [], same: [], differs: [], blocked: [] };
  if (entries.length === 0) return result;

  let first: UploadCheckResult[];
  try {
    first = await checkAll(
      parentId,
      entries.map((e) => ({ path: e.path, size: e.file.size })),
    );
  } catch {
    result.fresh = entries;
    return result;
  }

  const needHash: { entry: CollectedFile; res: UploadCheckResult }[] = [];
  const place = (entry: CollectedFile, res: UploadCheckResult) => {
    if (res.status === "new") result.fresh.push(entry);
    else if (res.status === "same") result.same.push(entry);
    else if (res.status === "blocked")
      result.blocked.push({ path: entry.path, reason: res.detail ?? "올릴 수 없는 위치입니다." });
    else
      result.differs.push({
        entry,
        fileId: res.file_id ?? 0,
        currentVersion: res.current_version ?? 0,
      });
  };

  entries.forEach((entry, i) => {
    const res = first[i];
    if (!res) result.fresh.push(entry);
    else if (res.status === "need_hash") needHash.push({ entry, res });
    else place(entry, res);
  });
  if (needHash.length === 0) return result;

  // 같은 이름·같은 크기만 해시한다. 진행률은 해시 대상 전체 바이트 기준.
  const totalBytes = needHash.reduce((sum, n) => sum + n.entry.file.size, 0);
  let doneBytes = 0;
  const hashed: { entry: CollectedFile; res: UploadCheckResult; hash: string | null }[] = [];
  for (const n of needHash) {
    const base = doneBytes;
    const hash = await hashFile(n.entry.file, (b) => onHashProgress?.(base + b, totalBytes));
    doneBytes += n.entry.file.size;
    hashed.push({ ...n, hash });
  }

  // 해시를 못 구했으면(보안 컨텍스트 아님) 다르다고 보고 묻는다.
  const withHash = hashed.filter((h) => h.hash !== null);
  for (const h of hashed) if (h.hash === null) place(h.entry, { ...h.res, status: "differs" });
  if (withHash.length === 0) return result;

  let second: UploadCheckResult[];
  try {
    second = await checkAll(
      parentId,
      withHash.map((h) => ({ path: h.entry.path, size: h.entry.file.size, content_hash: h.hash! })),
    );
  } catch {
    for (const h of withHash) place(h.entry, { ...h.res, status: "differs" });
    return result;
  }
  withHash.forEach((h, i) => {
    const res = second[i] ?? { ...h.res, status: "differs" as const };
    // 두 번째에도 need_hash 가 올 수는 없지만, 오면 모름으로 취급한다.
    place(h.entry, res.status === "need_hash" ? { ...res, status: "differs" } : res);
  });
  return result;
}

/** "a.pdf" → "a (1).pdf". taken 에 없는 첫 번호. */
export function numberedName(name: string, n: number): string {
  const dot = name.lastIndexOf(".");
  return dot > 0 ? `${name.slice(0, dot)} (${n})${name.slice(dot)}` : `${name} (${n})`;
}

/**
 * "새 이름으로" 를 고른 항목에 서버 기준으로 비어 있는 이름을 붙인다.
 * 화면 목록은 일부만 불러와 있을 수 있어 서버 판정(new)으로 확인한다.
 */
export async function assignFreeNames(
  entries: CollectedFile[],
  parentId: number | null,
): Promise<CollectedFile[]> {
  const out: CollectedFile[] = [];
  let pending = entries.map((entry) => ({ entry, n: 1 }));
  const claimed = new Set<string>();
  for (let round = 0; pending.length > 0 && round < 50; round++) {
    const candidates = pending.map(({ entry, n }) => {
      const parts = entry.path.split("/");
      const name = numberedName(parts.pop() ?? entry.file.name, n);
      return { entry, n, path: [...parts, name].join("/") };
    });
    const res = await checkAll(
      parentId,
      candidates.map((c) => ({ path: c.path, size: c.entry.file.size })),
    );
    const next: typeof pending = [];
    candidates.forEach((c, i) => {
      if (res[i]?.status === "new" && !claimed.has(c.path)) {
        claimed.add(c.path);
        const name = c.path.split("/").pop()!;
        out.push({
          path: c.path,
          file: new File([c.entry.file], name, {
            type: c.entry.file.type,
            lastModified: c.entry.file.lastModified,
          }),
        });
      } else {
        next.push({ entry: c.entry, n: c.n + 1 });
      }
    });
    pending = next;
  }
  return out;
}
