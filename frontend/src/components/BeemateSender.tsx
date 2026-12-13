/**
 * BeeMate 보내기 — 이 브라우저에서 내 다른 기기(폰 앱·다른 PC 탭)로 (spec/beemate.md 「PC 에서 보내기」).
 *
 * 파일을 넣는 길: 고르기 버튼, 끌어 놓기, 붙여넣기(Ctrl+V — 캡처한 화면을 바로 폰으로).
 * 보낼 곳은 사용자가 고른다. **지금 접속해 있는 기기**(BeeMate 앱을 켜 둔 폰, 드라이브에 로그인해 둔 브라우저)를
 * 위에 보여 주고, 꺼져 있는 ★ 기기는 아래에 따로 둔다(켜지면 받는다). 숨김·이 브라우저는 뺀다 — 서버의 "보낼 곳"
 * 규칙과 같다. 마지막에 고른 기기를 기억해 다음에 미리 골라 둔다(목록에 있을 때만).
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { type BeemateDevice, sendFile } from "@/api/beemate";
import { extractErrorMessage } from "@/api/client";
import { UploadIcon, XIcon } from "@/components/icons";
import { formatBytes } from "@/lib/format";

const LAST_TARGET_KEY = "beemate.lastTarget";
const PLATFORM_LABEL: Record<string, string> = { android: "안드로이드", ios: "iPhone", web: "PC" };

type SendStatus = "waiting" | "sending" | "done" | "error";

interface SendItem {
  key: number;
  file: File;
  target: BeemateDevice;
  status: SendStatus;
  sent: number;
  error?: string;
}

/** 서버 GET /devices(기본) 와 같은 규칙 — 관리용 전체 목록에서 고른다. */
export function sendTargets(devices: BeemateDevice[], selfId: number | null): BeemateDevice[] {
  return devices.filter((d) => d.id !== selfId && !d.is_hidden && (d.is_favorite || d.online));
}

let nextKey = 1;

export function BeemateSender({ devices, selfId }: { devices: BeemateDevice[]; selfId: number | null }) {
  const targets = useMemo(() => sendTargets(devices, selfId), [devices, selfId]);
  const [targetId, setTargetId] = useState<number | null>(() => {
    const saved = Number(localStorage.getItem(LAST_TARGET_KEY));
    return Number.isFinite(saved) && saved > 0 ? saved : null;
  });
  const [files, setFiles] = useState<File[]>([]);
  const [items, setItems] = useState<SendItem[]>([]);
  const [dragOver, setDragOver] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const running = useRef(false);

  // 고른 기기가 목록에서 빠지면(꺼짐·숨김) 고르기를 푼다. 후보가 하나뿐이면 그것을 골라 둔다.
  const online = targets.filter((d) => d.online);
  const offline = targets.filter((d) => !d.online);
  const target = targets.find((d) => d.id === targetId) ?? (online.length === 1 ? online[0] : null);

  const addFiles = useCallback((list: FileList | File[]) => {
    const arr = Array.from(list).filter((f) => f.size >= 0);
    if (arr.length) setFiles((prev) => [...prev, ...arr]);
  }, []);

  // 붙여넣기 — 입력란에 쓰는 중이 아닐 때만(기기 이름 바꾸기 등과 겹치지 않게)
  useEffect(() => {
    const onPaste = (e: ClipboardEvent) => {
      const el = document.activeElement;
      if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) return;
      const pasted = Array.from(e.clipboardData?.files ?? []);
      if (!pasted.length) return;
      e.preventDefault();
      // 캡처 이미지는 이름이 늘 image.png 라 받는 쪽에서 겹친다 — 시각을 붙인다
      const stamp = new Date().toISOString().replace(/[-:]/g, "").replace("T", "-").slice(0, 15);
      addFiles(
        pasted.map((f) =>
          f.name === "image.png" ? new File([f], `붙여넣기-${stamp}.png`, { type: f.type }) : f,
        ),
      );
    };
    window.addEventListener("paste", onPaste);
    return () => window.removeEventListener("paste", onPaste);
  }, [addFiles]);

  // 보내기 줄 — 한 번에 하나씩. 상태는 화면용 items 와 함께 ref 로도 들고 있어 루프가 최신 값을 본다.
  const itemsRef = useRef<SendItem[]>([]);
  const update = (fn: (list: SendItem[]) => SendItem[]) => {
    itemsRef.current = fn(itemsRef.current);
    setItems(itemsRef.current);
  };
  const patch = (key: number, p: Partial<SendItem>) =>
    update((list) => list.map((it) => (it.key === key ? { ...it, ...p } : it)));

  const pump = async () => {
    if (running.current) return;
    running.current = true;
    try {
      for (let it = itemsRef.current.find((x) => x.status === "waiting"); it; it = itemsRef.current.find((x) => x.status === "waiting")) {
        const cur = it;
        patch(cur.key, { status: "sending", sent: 0 });
        try {
          await sendFile(cur.file, cur.target.id, selfId, (sent) => patch(cur.key, { sent }));
          patch(cur.key, { status: "done", sent: cur.file.size });
          setTimeout(() => update((list) => list.filter((x) => x.key !== cur.key)), 5000);
        } catch (err) {
          patch(cur.key, { status: "error", error: extractErrorMessage(err, "보내지 못했습니다.") });
        }
      }
    } finally {
      running.current = false;
    }
  };

  const send = () => {
    if (!target || !files.length) return;
    localStorage.setItem(LAST_TARGET_KEY, String(target.id));
    setTargetId(target.id);
    const added = files.map((file) => ({ key: nextKey++, file, target, status: "waiting" as const, sent: 0 }));
    update((list) => [...list, ...added]);
    setFiles([]);
    void pump();
  };

  const retry = (it: SendItem) => {
    patch(it.key, { status: "waiting", error: undefined, sent: 0 });
    void pump();
  };

  const total = files.reduce((s, f) => s + f.size, 0);

  return (
    <section className="card p-0" aria-label="보내기">
      <div className="border-b border-token px-4 py-2">
        <h2 className="text-sm font-semibold">보내기</h2>
        <p className="text-xs text-muted">
          이 브라우저에서 내 다른 기기(폰 앱·다른 PC)로 보냅니다. 보낸 파일은 드라이브의 BeeMate
          폴더에 30일 동안 남습니다(저장 용량에 포함).
        </p>
      </div>

      <div className="space-y-3 p-4">
        <div
          role="button"
          tabIndex={0}
          aria-label="보낼 파일 고르기"
          className={`flex cursor-pointer flex-col items-center justify-center gap-1 rounded-lg border-2 border-dashed px-4 py-6 text-center text-sm ${dragOver ? "border-[color:var(--accent)] text-accent" : "border-token text-muted"}`}
          onClick={() => inputRef.current?.click()}
          onKeyDown={(e) => {
            if (e.key === "Enter" || e.key === " ") inputRef.current?.click();
          }}
          onDragOver={(e) => {
            e.preventDefault();
            setDragOver(true);
          }}
          onDragLeave={() => setDragOver(false)}
          onDrop={(e) => {
            e.preventDefault();
            setDragOver(false);
            addFiles(e.dataTransfer.files);
          }}
        >
          <UploadIcon width={22} height={22} />
          <span>
            파일을 여기로 끌어 놓거나 <span className="text-accent underline">눌러서 고르기</span>
          </span>
          <span className="text-xs">캡처한 화면은 Ctrl+V 로 붙여넣기</span>
          <input
            ref={inputRef}
            type="file"
            multiple
            hidden
            data-testid="beemate-send-input"
            onChange={(e) => {
              if (e.target.files) addFiles(e.target.files);
              e.target.value = "";
            }}
          />
        </div>

        {files.length > 0 && (
          <ul className="space-y-1 text-sm" aria-label="보낼 파일">
            {files.map((f, i) => (
              <li key={`${f.name}-${i}`} className="flex items-center gap-2">
                <span className="min-w-0 flex-1 truncate">{f.name}</span>
                <span className="shrink-0 text-xs text-muted">{formatBytes(f.size)}</span>
                <button
                  className="btn btn-ghost px-1"
                  aria-label={`${f.name} 빼기`}
                  onClick={() => setFiles((list) => list.filter((_, j) => j !== i))}
                >
                  <XIcon width={14} height={14} />
                </button>
              </li>
            ))}
          </ul>
        )}

        <div>
          <div className="label mb-1">보낼 곳 — 지금 접속 중</div>
          {online.length === 0 ? (
            <p className="text-sm text-muted">
              접속 중인 기기가 없습니다. 폰에서 BeeMate 앱을 켜 두거나 다른 PC 에서 드라이브에 로그인해 두세요.
            </p>
          ) : (
            <div className="flex flex-wrap gap-2" role="radiogroup" aria-label="접속 중인 기기">
              {online.map((d) => (
                <TargetChip key={d.id} d={d} on={target?.id === d.id} onPick={() => setTargetId(d.id)} />
              ))}
            </div>
          )}
          {offline.length > 0 && (
            <>
              <div className="label mb-1 mt-3">꺼져 있는 ★ 기기 — 켜지면 받습니다(24시간 보관)</div>
              <div className="flex flex-wrap gap-2 opacity-80" role="radiogroup" aria-label="꺼져 있는 즐겨찾기 기기">
                {offline.map((d) => (
                  <TargetChip key={d.id} d={d} on={target?.id === d.id} onPick={() => setTargetId(d.id)} />
                ))}
              </div>
            </>
          )}
        </div>

        <button className="btn btn-primary" disabled={!target || files.length === 0} onClick={send}>
          {files.length === 0
            ? "보낼 파일을 넣어 주세요"
            : !target
              ? "보낼 곳을 고르세요"
              : `${files.length}개 (${formatBytes(total)}) → ${target.name} 로 보내기`}
        </button>

        {items.length > 0 && (
          <ul className="divide-token rounded-lg border border-token" aria-label="보내는 중">
            {items.map((it) => {
              const pct = it.file.size ? Math.min(100, Math.round((it.sent / it.file.size) * 100)) : 100;
              return (
                <li key={it.key} className="flex items-center gap-3 px-3 py-2 text-sm">
                  <div className="min-w-0 flex-1">
                    <div className="truncate font-medium">{it.file.name}</div>
                    <div className={`text-xs ${it.status === "error" ? "text-danger" : "text-muted"}`}>
                      → {it.target.name} ·{" "}
                      {it.status === "waiting"
                        ? "기다리는 중"
                        : it.status === "sending"
                          ? `${formatBytes(it.sent)} / ${formatBytes(it.file.size)} (${pct}%)`
                          : it.status === "done"
                            ? "보냈습니다"
                            : it.error}
                    </div>
                    {it.status === "sending" && (
                      <div className="mt-1 h-1 overflow-hidden rounded bg-muted-token">
                        <div className="h-full bg-[color:var(--accent)]" style={{ width: `${pct}%` }} />
                      </div>
                    )}
                  </div>
                  {it.status === "error" && (
                    <button className="btn btn-secondary" onClick={() => retry(it)}>
                      다시 보내기
                    </button>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </section>
  );
}

function TargetChip({ d, on, onPick }: { d: BeemateDevice; on: boolean; onPick: () => void }) {
  return (
    <button
      role="radio"
      aria-checked={on}
      className={`flex items-center gap-2 rounded-full border-2 px-3 py-1.5 text-sm ${on ? "border-[color:var(--accent)] font-semibold text-accent" : "border-token"}`}
      onClick={onPick}
    >
      <span
        className={`inline-block h-2 w-2 rounded-full ${d.online ? "bg-[color:var(--success)]" : "bg-muted-token"}`}
      />
      {d.is_favorite && <span aria-label="즐겨찾기">★</span>}
      <span>{d.name}</span>
      <span className="text-xs text-muted">{PLATFORM_LABEL[d.platform] ?? d.platform}</span>
    </button>
  );
}
