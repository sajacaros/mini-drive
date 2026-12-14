/** 업로드 담기 창(UploadStagingModal)의 순수 함수들. */

/** "a.pdf" → "a (1).pdf". taken 에 없는 첫 번호를 고른다. */
export function nextFreeName(name: string, taken: Set<string>): string {
  const dot = name.lastIndexOf(".");
  const hasExt = dot > 0;
  const base = hasExt ? name.slice(0, dot) : name;
  const ext = hasExt ? name.slice(dot) : "";
  for (let i = 1; ; i++) {
    const candidate = `${base} (${i})${ext}`;
    if (!taken.has(candidate)) return candidate;
  }
}

/** 같은 파일을 두 번 고른 경우를 알아보는 키. 선택창이 주는 정보로는 이 정도가 최선이다. */
function stagingKey(f: File): string {
  return `${f.name}|${f.size}|${f.lastModified}`;
}

/** 기존 담기 목록에 새로 고른 파일을 덧붙인다(같은 파일 재선택은 무시). */
export function mergeStaged(current: File[], picked: File[]): File[] {
  const seen = new Set(current.map(stagingKey));
  const out = [...current];
  for (const f of picked) {
    const key = stagingKey(f);
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(f);
  }
  return out;
}
