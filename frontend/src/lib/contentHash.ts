/**
 * 파일 내용 해시 — 업로드 중복 판정용. 서버 `backend/app/services/content_hash.py` 와 정의가 같아야 한다.
 *
 *   내용을 8 MiB 조각으로 자르고(빈 파일은 조각 0개)
 *   content_hash = hex( SHA-256( SHA-256(조각1) ‖ SHA-256(조각2) ‖ … ) )
 *
 * crypto.subtle 은 스트리밍 해시를 못 하지만 조각 단위면 8 MiB 씩 네이티브로 해시할 수 있다.
 * 조각 몇 개를 동시에 돌려 10 GB 도 메모리 수십 MB 로, 사실상 디스크 읽기 속도로 끝난다.
 *
 * crypto.subtle 은 보안 컨텍스트(https, localhost)에서만 있다. 없으면 null — 호출자는 "모름"으로
 * 보고 사용자에게 묻는다(같다고 단정해 건너뛰지 않는다).
 */

export const HASH_CHUNK = 8 * 1024 * 1024;
const CONCURRENCY = 4;

function toHex(buf: ArrayBuffer): string {
  return Array.from(new Uint8Array(buf), (b) => b.toString(16).padStart(2, "0")).join("");
}

export async function hashFile(
  file: Blob,
  onProgress?: (hashedBytes: number) => void,
): Promise<string | null> {
  const subtle = globalThis.crypto?.subtle;
  if (!subtle) return null;

  const count = Math.ceil(file.size / HASH_CHUNK);
  const digests = new Uint8Array(count * 32);
  let next = 0;
  let hashed = 0;

  const worker = async () => {
    for (;;) {
      const i = next++;
      if (i >= count) return;
      const chunk = file.slice(i * HASH_CHUNK, Math.min(file.size, (i + 1) * HASH_CHUNK));
      const digest = await subtle.digest("SHA-256", await chunk.arrayBuffer());
      digests.set(new Uint8Array(digest), i * 32);
      hashed += chunk.size;
      onProgress?.(hashed);
    }
  };
  await Promise.all(Array.from({ length: Math.min(CONCURRENCY, count) }, worker));
  return toHex(await subtle.digest("SHA-256", digests));
}
