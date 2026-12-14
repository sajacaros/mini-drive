/**
 * 같은 이름·다른 내용 파일을 어떻게 올릴지 묻는다(uploadDedupe.ts 의 differs).
 *
 * 기본값은 "새 버전으로" — 드라이브에서 같은 이름 파일을 다시 올리는 건 대개 고친 판을 올리는
 * 것이고, 옛 내용은 버전 기록에 남으니 잃을 것이 없다. 닫기(✕)는 업로드 전체 취소다.
 */

import { useState } from "react";

import { Modal } from "@/components/Modal";
import type { DiffersEntry } from "@/lib/uploadDedupe";

export type ConflictChoice = "version" | "rename" | "skip";

const LABEL: Record<ConflictChoice, string> = {
  version: "새 버전으로",
  rename: "새 이름으로",
  skip: "건너뛰기",
};

const ALL: Record<ConflictChoice, string> = {
  version: "모두 새 버전",
  rename: "모두 새 이름",
  skip: "모두 건너뛰기",
};

interface Props {
  items: DiffersEntry[] | null;
  onConfirm: (choices: ConflictChoice[]) => void;
  onCancel: () => void;
}

export function UploadConflictModal({ items, onConfirm, onCancel }: Props) {
  // 묻는 회차마다 새로 마운트된다(호출자가 key 를 바꾼다) — 초기값이 곧 기본 선택이다.
  const [choices, setChoices] = useState<ConflictChoice[]>(() =>
    (items ?? []).map(() => "version"),
  );

  const list = items ?? [];
  const setAll = (c: ConflictChoice) => setChoices(list.map(() => c));

  return (
    <Modal
      open={items !== null}
      title="같은 이름의 파일이 있습니다"
      onClose={onCancel}
      footer={
        <>
          <button className="btn btn-secondary" onClick={onCancel}>
            업로드 취소
          </button>
          <button
            className="btn btn-primary"
            data-testid="upload-conflict-confirm"
            onClick={() => onConfirm(choices)}
          >
            계속
          </button>
        </>
      }
    >
      <p className="mb-3 text-sm text-muted">
        내용이 다른 파일 {list.length}개가 이미 같은 이름으로 있습니다. 새 버전으로 올리면 지금
        파일은 버전 기록에 남습니다.
      </p>
      {list.length > 1 && (
        <div className="mb-3 flex flex-wrap gap-2">
          {(Object.keys(ALL) as ConflictChoice[]).map((c) => (
            <button key={c} className="btn btn-secondary px-2 py-1 text-xs" onClick={() => setAll(c)}>
              {ALL[c]}
            </button>
          ))}
        </div>
      )}
      <ul className="divide-token" data-testid="upload-conflict-list">
        {list.map((d, i) => (
          <li key={d.entry.path} className="flex items-center gap-2 py-2">
            <div className="min-w-0 flex-1">
              <div className="truncate text-sm font-medium" title={d.entry.path}>
                {d.entry.path}
              </div>
              <div className="text-xs text-muted">지금 v{d.currentVersion}</div>
            </div>
            <select
              className="input w-auto shrink-0 py-1 text-sm"
              aria-label={`${d.entry.path} 처리 방법`}
              value={choices[i] ?? "version"}
              onChange={(e) =>
                setChoices((cur) =>
                  cur.map((c, j) => (j === i ? (e.target.value as ConflictChoice) : c)),
                )
              }
            >
              {(Object.keys(LABEL) as ConflictChoice[]).map((c) => (
                <option key={c} value={c}>
                  {LABEL[c]}
                </option>
              ))}
            </select>
          </li>
        ))}
      </ul>
    </Modal>
  );
}
