/**
 * 업로드 담기 — 파일을 고르면 바로 보내지 않고 여기에 모았다가 한꺼번에 올린다.
 *
 * 휴대폰 파일 선택창(안드로이드 "파일" 앱 등)은 한 번 누르면 그 파일 하나만 돌려주고 닫힌다.
 * 여러 개를 고르려면 길게 눌러야 하는데 이걸 아는 사람이 드물다. 그래서 선택창을 몇 번이고
 * 다시 열어 담을 수 있게 하고, "업로드"는 사용자가 직접 누르게 한다.
 *
 * 폴더에 같은 이름이 이미 있는 파일은 표시만 한다. 실제 처리는 업로드를 누른 뒤 서버 판정으로
 * 정한다(uploadDedupe.ts — 같은 내용이면 건너뛰고, 다르면 새 버전/새 이름/건너뛰기를 묻는다).
 * 담긴 목록 안에서 이름이 겹치는 것은 서버 판정으로 못 가리므로(둘 다 "새 파일") 여기서 새 이름을
 * 붙이게 한다.
 */

import { Modal } from "@/components/Modal";
import { PlusIcon, UploadIcon, XIcon } from "@/components/icons";
import { formatBytes } from "@/lib/format";
import { nextFreeName } from "@/lib/uploadStaging";

interface UploadStagingModalProps {
  files: File[] | null;
  /** 현재 폴더에 이미 있는 이름들(파일·폴더 모두). */
  existingNames: Set<string>;
  onAddMore: () => void;
  onChange: (files: File[]) => void;
  onClose: () => void;
  onUpload: (files: File[]) => void;
}

export function UploadStagingModal({
  files,
  existingNames,
  onAddMore,
  onChange,
  onClose,
  onUpload,
}: UploadStagingModalProps) {
  const list = files ?? [];

  // inFolder: 폴더에 같은 이름이 있다(업로드 때 확인). dup: 담긴 목록 안 앞 항목과 같은 이름.
  const inFolder = new Set<number>();
  const conflicts = new Set<number>();
  const seenNames = new Set<string>();
  list.forEach((f, i) => {
    if (seenNames.has(f.name)) conflicts.add(i);
    else if (existingNames.has(f.name)) inFolder.add(i);
    seenNames.add(f.name);
  });

  const totalBytes = list.reduce((sum, f) => sum + f.size, 0);

  const remove = (index: number) => onChange(list.filter((_, i) => i !== index));

  const rename = (index: number) => {
    const taken = new Set([...existingNames, ...list.map((f) => f.name)]);
    const f = list[index];
    if (!f) return;
    // File 은 Blob 을 참조할 뿐이라 내용 복사가 일어나지 않는다.
    const renamed = new File([f], nextFreeName(f.name, taken), {
      type: f.type,
      lastModified: f.lastModified,
    });
    onChange(list.map((x, i) => (i === index ? renamed : x)));
  };

  const renameAll = () => {
    const taken = new Set([...existingNames, ...list.map((f) => f.name)]);
    onChange(
      list.map((f, i) => {
        if (!conflicts.has(i)) return f;
        const name = nextFreeName(f.name, taken);
        taken.add(name);
        return new File([f], name, {
          type: f.type,
          lastModified: f.lastModified,
        });
      }),
    );
  };

  return (
    <Modal
      open={files !== null}
      title="파일 업로드"
      onClose={onClose}
      footer={
        <>
          <button className="btn btn-secondary" onClick={onAddMore}>
            <PlusIcon width={16} height={16} />
            파일 추가
          </button>
          <button
            className="btn btn-primary"
            disabled={list.length === 0}
            data-testid="upload-staging-confirm"
            onClick={() => onUpload(list)}
          >
            <UploadIcon width={16} height={16} />
            {list.length > 0 ? `${list.length}개 업로드` : "업로드"}
          </button>
        </>
      }
    >
      {list.length === 0 ? (
        <p className="text-sm text-muted">"파일 추가"를 눌러 올릴 파일을 담으세요.</p>
      ) : (
        <>
          <p className="mb-2 text-sm text-muted">
            {list.length}개 · {formatBytes(totalBytes)} — "파일 추가"로 더 담을 수 있습니다.
          </p>
          {conflicts.size > 0 && (
            <div className="mb-2 flex items-center justify-between gap-2 rounded border border-[var(--warning)] px-3 py-2 text-sm text-warning">
              <span>담은 파일 중 이름이 겹치는 것이 {conflicts.size}개 있습니다.</span>
              <button className="btn btn-ghost shrink-0 px-2 py-1 text-sm" onClick={renameAll}>
                모두 새 이름으로
              </button>
            </div>
          )}
          <ul className="divide-token" data-testid="upload-staging-list">
            {list.map((f, i) => (
              <li key={`${i}:${f.name}`} className="flex items-center gap-2 py-2">
                <div className="min-w-0 flex-1">
                  <div className="truncate text-sm font-medium" title={f.name}>
                    {f.name}
                  </div>
                  <div className="text-xs text-muted">
                    {formatBytes(f.size)}
                    {conflicts.has(i) && <span className="ml-2 text-warning">이름 겹침</span>}
                    {inFolder.has(i) && (
                      <span className="ml-2 text-muted">· 폴더에 같은 이름 있음 (올릴 때 확인)</span>
                    )}
                  </div>
                </div>
                {conflicts.has(i) && (
                  <button
                    className="btn btn-ghost shrink-0 px-2 py-1 text-xs"
                    onClick={() => rename(i)}
                  >
                    새 이름으로
                  </button>
                )}
                <button
                  className="btn btn-ghost shrink-0 p-1"
                  aria-label={`${f.name} 빼기`}
                  onClick={() => remove(i)}
                >
                  <XIcon width={16} height={16} />
                </button>
              </li>
            ))}
          </ul>
        </>
      )}
    </Modal>
  );
}
