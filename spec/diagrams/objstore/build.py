#!/usr/bin/env python3
"""objstore 아키텍처 다이어그램 생성기 (diagram-design 기본 에디토리얼 스킨).

    python3 spec/diagrams/objstore/build.py      # 같은 폴더에 *.html 을 만든다
    node spec/diagrams/objstore/export.mjs       # *.html → *.png (frontend 의 playwright 사용)

원본: spec/objstore-design.md. 좌표는 모두 4의 배수.
"""
from __future__ import annotations

import pathlib
from html import escape

OUT = pathlib.Path(__file__).resolve().parent

# ── 토큰 (style-guide.md 기본값) ────────────────────────────────────────────
PAPER = "#f5f5f5"
INK = "#2d3142"
MUTED = "#4f5d75"
SOFT = "#7a8399"
ACCENT = "#eb6c36"
LINK = "#2e5aa8"
SANS = "'Geist','Noto Sans KR',sans-serif"
MONO = "'Geist Mono','Noto Sans KR',monospace"

KIND = {  # fill, stroke, tag stroke, tag text
    "focal": ("rgba(235,108,54,0.08)", ACCENT, "rgba(235,108,54,0.50)", ACCENT),
    "backend": ("#ffffff", INK, "rgba(45,49,66,0.40)", INK),
    "store": ("rgba(45,49,66,0.05)", MUTED, "rgba(79,93,117,0.50)", MUTED),
    "external": ("rgba(45,49,66,0.03)", "rgba(45,49,66,0.30)", "rgba(45,49,66,0.22)", SOFT),
    "input": ("rgba(79,93,117,0.10)", SOFT, "rgba(122,131,153,0.40)", SOFT),
}
COLOR = {"muted": (MUTED, "arrow"), "accent": (ACCENT, "arrow-accent"), "link": (LINK, "arrow-link")}


def tw(text: str, size: float = 8, mono: bool = True) -> float:
    """대략적인 글자 폭(px)."""
    w = 0.0
    for ch in text:
        if ord(ch) >= 0x1100:
            w += size * 1.0
        else:
            w += size * (0.62 if mono else 0.56)
    return w


def r4(v: float) -> int:
    return int((v + 3) // 4 * 4)


class Svg:
    def __init__(self, slug: str, w: int, h: int, title: str, desc: str):
        self.slug, self.w, self.h, self.title, self.desc = slug, w, h, title, desc
        self.zones: list[str] = []
        self.arrows: list[str] = []
        self.labels: list[str] = []
        self.nodes: list[str] = []
        self.top: list[str] = []

    # ── 영역 ──
    def zone(self, x, y, w, h, label):
        lw = r4(tw(label, 7) * 1.25 + 12)
        self.zones.append(
            f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="8" fill="rgba(45,49,66,0.02)" '
            f'stroke="rgba(45,49,66,0.12)" stroke-width="0.8"/>'
            f'<rect x="{x + 12}" y="{y + 4}" width="{lw}" height="12" rx="2" fill="{PAPER}"/>'
            f'<text x="{x + 12 + lw / 2}" y="{y + 13}" fill="rgba(45,49,66,0.45)" font-size="7" '
            f'font-family="{MONO}" text-anchor="middle" letter-spacing="0.14em">{escape(label)}</text>')

    # ── 노드 ──
    def node(self, x, y, w, h, kind, tag, name, subs=(), num=None, dashed=False):
        fill, stroke, tstroke, ttext = KIND[kind]
        dash = ' stroke-dasharray="4,3"' if dashed else ""
        tgw = r4(tw(tag, 7) * 1.2 + 10)
        cx = x + w / 2
        lines = [f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="6" fill="{PAPER}"/>',
                 f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="6" fill="{fill}" stroke="{stroke}" stroke-width="1"{dash}/>',
                 f'<rect x="{x + 8}" y="{y + 8}" width="{tgw}" height="12" rx="2" fill="transparent" stroke="{tstroke}" stroke-width="0.8"/>',
                 f'<text x="{x + 8 + tgw / 2}" y="{y + 17}" fill="{ttext}" font-size="7" font-family="{MONO}" '
                 f'text-anchor="middle" letter-spacing="0.08em">{escape(tag)}</text>']
        if num:
            lines.append(f'<text x="{x + w - 8}" y="{y + h - 8}" fill="rgba(45,49,66,0.06)" font-size="28" '
                         f'font-weight="600" font-family="{MONO}" text-anchor="end">{num}</text>')
        n = len(subs)
        top = y + h / 2 - (n * 14) / 2 + 6 + (8 if h >= 88 else 4)
        lines.append(f'<text x="{cx}" y="{top}" fill="{INK}" font-size="12" font-weight="600" '
                     f'font-family="{SANS}" text-anchor="middle">{escape(name)}</text>')
        for i, s in enumerate(subs):
            lines.append(f'<text x="{cx}" y="{top + 16 + i * 14}" fill="{MUTED}" font-size="9" '
                         f'font-family="{MONO}" text-anchor="middle">{escape(s)}</text>')
        self.nodes.append("".join(lines))

    def raw(self, s, layer="nodes"):
        getattr(self, layer).append(s)

    def text(self, x, y, s, size=9, color=MUTED, mono=False, anchor="middle", weight=None, italic=False, layer="nodes"):
        fam = MONO if mono else SANS
        wt = f' font-weight="{weight}"' if weight else ""
        it = ' font-style="italic"' if italic else ""
        getattr(self, layer).append(
            f'<text x="{x}" y="{y}" fill="{color}" font-size="{size}" font-family="{fam}" '
            f'text-anchor="{anchor}"{wt}{it}>{escape(s)}</text>')

    # ── 화살표 ──
    def path(self, d, color="muted", dashed=False, width=1.2, marker=True, open_marker=False):
        c, m = COLOR[color]
        if open_marker:
            m = "arrow-open"
        dash = ' stroke-dasharray="4,3"' if dashed else ""
        mk = f' marker-end="url(#{m})"' if marker else ""
        self.arrows.append(f'<path d="{d}" fill="none" stroke="{c}" stroke-width="{width}"{dash}{mk}/>')

    def label(self, cx, line_y, s, color="muted", above=True):
        """수평 선분 위(또는 아래)에 6px 띄운 라벨."""
        c = COLOR[color][0]
        w = r4(tw(s) * 1.06 + 8)
        if above:
            ry, ty = line_y - 20, line_y - 11
        else:
            ry, ty = line_y + 8, line_y + 17
        self.labels.append(
            f'<rect x="{cx - w / 2}" y="{ry}" width="{w}" height="12" rx="2" fill="{PAPER}"/>'
            f'<text x="{cx}" y="{ty}" fill="{c}" font-size="8" font-family="{MONO}" text-anchor="middle" '
            f'letter-spacing="0.06em">{escape(s)}</text>')

    def vlabel(self, line_x, cy, s, color="muted", side="right"):
        """수직 선분 옆에 8px 띄운 라벨."""
        c = COLOR[color][0]
        w = r4(tw(s) * 1.06 + 8)
        x = line_x + 8 if side == "right" else line_x - 8 - w
        self.labels.append(
            f'<rect x="{x}" y="{cy - 8}" width="{w}" height="12" rx="2" fill="{PAPER}"/>'
            f'<text x="{x + w / 2}" y="{cy + 1}" fill="{c}" font-size="8" font-family="{MONO}" text-anchor="middle" '
            f'letter-spacing="0.06em">{escape(s)}</text>')

    # ── 범례 ──
    def legend(self, y, items):
        out = [f'<line x1="40" y1="{y - 8}" x2="{self.w - 40}" y2="{y - 8}" stroke="rgba(45,49,66,0.10)" stroke-width="0.8"/>',
               f'<text x="40" y="{y + 8}" fill="{MUTED}" font-size="8" font-family="{MONO}" letter-spacing="0.18em">LEGEND</text>']
        x = 40
        for kind, text in items:
            ly = y + 24
            if kind in KIND:
                fill, stroke, *_ = KIND[kind]
                out.append(f'<rect x="{x}" y="{ly - 8}" width="14" height="10" rx="2" fill="{fill}" stroke="{stroke}" stroke-width="1"/>')
            elif kind == "zone":
                out.append(f'<rect x="{x}" y="{ly - 8}" width="14" height="10" rx="2" fill="rgba(45,49,66,0.02)" stroke="rgba(45,49,66,0.25)" stroke-width="0.8"/>')
            else:
                color, dashed = {"link": ("link", False), "accent": ("accent", False), "muted": ("muted", False),
                                 "dashed": ("muted", True), "open": ("muted", True)}[kind]
                c, m = COLOR[color]
                if kind == "open":
                    m = "arrow-open"
                dash = ' stroke-dasharray="4,3"' if dashed else ""
                out.append(f'<line x1="{x}" y1="{ly - 3}" x2="{x + 28}" y2="{ly - 3}" stroke="{c}" stroke-width="1.2"{dash} marker-end="url(#{m})"/>')
            tx = x + (20 if kind in KIND or kind == "zone" else 36)
            out.append(f'<text x="{tx}" y="{ly}" fill="{MUTED}" font-size="9" font-family="{SANS}">{escape(text)}</text>')
            x = tx + r4(tw(text, 9, mono=False) + 28)
        self.top.append("".join(out))

    def render(self) -> str:
        return f'''<svg viewBox="0 0 {self.w} {self.h}" xmlns="http://www.w3.org/2000/svg" role="img" aria-labelledby="{self.slug}-title {self.slug}-desc">
<title id="{self.slug}-title">{escape(self.title)}</title>
<desc id="{self.slug}-desc">{escape(self.desc)}</desc>
<defs>
<marker id="arrow" markerWidth="8" markerHeight="6" refX="7" refY="3" orient="auto"><polygon points="0 0, 8 3, 0 6" fill="{MUTED}"/></marker>
<marker id="arrow-accent" markerWidth="8" markerHeight="6" refX="7" refY="3" orient="auto"><polygon points="0 0, 8 3, 0 6" fill="{ACCENT}"/></marker>
<marker id="arrow-link" markerWidth="8" markerHeight="6" refX="7" refY="3" orient="auto"><polygon points="0 0, 8 3, 0 6" fill="{LINK}"/></marker>
<marker id="arrow-open" markerWidth="8" markerHeight="6" refX="7" refY="3" orient="auto"><polyline points="0 0, 8 3, 0 6" fill="none" stroke="{MUTED}" stroke-width="1.2"/></marker>
</defs>
<rect width="100%" height="100%" fill="{PAPER}"/>
{"".join(self.zones)}
{"".join(self.arrows)}
{"".join(self.labels)}
{"".join(self.nodes)}
{"".join(self.top)}
</svg>'''


PAGE = """<!DOCTYPE html>
<html lang="ko">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>{title}</title>
<link href="https://fonts.googleapis.com/css2?family=Instrument+Serif:ital@0;1&family=Geist:wght@400;500;600&family=Geist+Mono:wght@400;500;600&family=Noto+Sans+KR:wght@400;500;700&family=Noto+Serif+KR:wght@400&display=swap" rel="stylesheet">
<style>
*,*::before,*::after{{box-sizing:border-box;margin:0;padding:0}}
body{{font-family:'Geist','Noto Sans KR',system-ui,sans-serif;background:#f5f5f5;color:#2d3142;min-height:100vh;display:flex;align-items:center;justify-content:center;padding:3rem 2rem}}
.frame{{max-width:1240px;width:100%}}
.eyebrow{{font-family:'Geist Mono','Noto Sans KR',monospace;font-size:.66rem;font-weight:500;letter-spacing:.18em;text-transform:uppercase;color:#4f5d75;margin-bottom:.5rem}}
h1{{font-family:'Instrument Serif','Noto Serif KR',serif;font-size:clamp(1.5rem,2.4vw + .75rem,2rem);font-weight:400;letter-spacing:-.02em;line-height:1.2;margin-bottom:.4rem}}
.sub{{color:#4f5d75;font-size:.9rem;margin-bottom:1.5rem}}
svg{{width:100%;min-width:900px;display:block}}
.foot{{margin-top:1rem;padding-top:.6rem;border-top:1px solid rgba(45,49,66,.12);font-family:'Geist Mono','Noto Sans KR',monospace;font-size:.68rem;color:#7a8399}}
</style>
</head>
<body>
<div class="frame">
<p class="eyebrow">{eyebrow}</p>
<h1>{title}</h1>
<p class="sub">{sub}</p>
{svg}
<p class="foot">objstore · spec/objstore-design.md {ref} · Mini Drive</p>
</div>
</body>
</html>
"""


def write(slug, svg: Svg, eyebrow, sub, ref):
    (OUT / f"{slug}.html").write_text(
        PAGE.format(title=escape(svg.title), eyebrow=escape(eyebrow), sub=escape(sub), svg=svg.render(), ref=ref),
        encoding="utf-8")


# ═══════════════════════════════════════════════════════════════════════════
# 01 전체 구성도
# ═══════════════════════════════════════════════════════════════════════════
def overview():
    s = Svg("objstore-overview", 1200, 640, "objstore 전체 구성",
            "Mini Drive 백엔드와 nginx 가 S3 로 API 서비스를 부르고, API 서비스가 PostgreSQL 에 메타데이터를, "
            "배치 서비스에 그룹 배정을 묻고, 데이터 노드 15개(DC 3개 × 호스트 5개)에 blob 을 읽고 쓰며, 데이터 노드는 배치 서비스에 하트비트를 보내는 구성도.")
    s.zone(24, 176, 200, 216, "MINI DRIVE")
    s.zone(560, 216, 616, 336, "DATA NODES × 15 · DC 3 × HOST 5")

    # 화살표
    s.path("M 208,240 H 280", "link"); s.label(244, 240, "S3", "link")
    s.path("M 208,336 H 280", "link"); s.label(244, 336, "PRESIGN", "link")
    s.path("M 360,368 V 456"); s.vlabel(360, 412, "METADATA")
    s.path("M 400,208 V 104 Q 400,96 408,96 H 596", "muted"); s.label(500, 96, "ASSIGN · MAP · SUSPECT")
    s.path("M 440,288 H 556", "accent", width=1.4); s.label(500, 288, "BLOB I/O", "accent")
    s.path("M 760,216 V 132"); s.vlabel(760, 176, "HEARTBEAT 5s", side="left")
    s.path("M 800,128 V 212", dashed=True, width=1); s.vlabel(800, 172, "DROP · SYNC · MOVE")

    # 노드
    s.node(40, 208, 168, 64, "input", "APP", "Mini Drive 백엔드", ["boto3 · SigV4"])
    s.node(40, 304, 168, 64, "input", "GW", "nginx", ["/_s3/ presigned GET"])
    s.node(280, 208, 160, 160, "focal", "API", "API 서비스", ["Spring Boot 4 · JDK 25", "SigV4 · S3 해석", "데이터 라우팅", "GC · 멀티파트 만료"])
    s.node(280, 456, 160, 72, "store", "DB", "PostgreSQL", ["objstore DB", "버킷 · 객체 · 세그먼트"])
    s.node(600, 64, 240, 64, "backend", "CTL", "배치 서비스", ["하트비트 · 그룹 · 대체 · 재균형"])

    # 데이터 노드 격자 — 가상 클러스터 맵(교재 그림 9): 한 줄이 DC 하나, 칸 하나가 호스트(= 데이터 노드) 하나
    for i in range(15):
        row, col = divmod(i, 5)
        x, y = 648 + col * 100, 244 + row * 44
        if col == 0:
            s.text(608, y + 22, f"dc{row + 1}", size=10, color=MUTED, mono=True, weight="600")
        s.raw(f'<rect x="{x}" y="{y}" width="80" height="34" rx="4" fill="#ffffff" stroke="{INK}" stroke-width="0.8"/>')
        s.text(x + 40, y + 21, f"dn{i + 1}", size=10, color=INK, weight="600")
    s.text(868, 386, "노드마다 · 볼륨 파일(needle 이어 쓰기) + data.db(SQLite object_mapping)", size=9, color=MUTED, mono=True)
    # 그룹 칩
    chips = [("복제 그룹 × 4", "3노드(1/1/1) · 1 MiB 미만", "store"),
             ("4+2 그룹 × 1", "6노드(2/2/2) · 1–4 MiB", "store"),
             ("8+4 그룹 × 1", "12노드(4/4/4) · 4 MiB 이상", "focal")]
    for i, (a, b, k) in enumerate(chips):
        x = 584 + i * 192
        fill, stroke, *_ = KIND[k]
        s.raw(f'<rect x="{x}" y="{404}" width="176" height="52" rx="6" fill="{fill}" stroke="{stroke}" stroke-width="1"/>')
        s.text(x + 88, 426, a, size=11, color=INK, weight="600")
        s.text(x + 88, 442, b, size=9, color=MUTED, mono=True)
    s.text(868, 484, "그룹 = 같은 데이터를 나눠 가진 노드 묶음 · blob 주소 = (그룹, UUID)", size=10, color=INK)
    s.text(868, 504, "구성원은 호스트가 모두 다르고 한 DC 에 상한(m · 복제 2) 이하 · 쓰기는 전원 성공 후 응답", size=9, color=MUTED, mono=True)
    s.text(868, 524, "구성원 순서 = 주 노드(복제) / 조각 번호(소거 코드)", size=9, color=MUTED, mono=True)

    s.legend(588, [("focal", "중심 서비스"), ("backend", "제어 서비스"), ("store", "저장소"), ("input", "호출자"),
                   ("link", "S3 요청"), ("accent", "데이터 경로"), ("muted", "제어 요청"), ("dashed", "지시(하트비트 응답)")])
    write("01-overview", s, "Architecture · objstore", "S3 호환 객체 저장소 — 교재 9장 구조를 단일 머신 15노드(DC 3 × 호스트 5)로 구현", "0.2 · 2")


# ═══════════════════════════════════════════════════════════════════════════
# 시퀀스 공용
# ═══════════════════════════════════════════════════════════════════════════
class Seq(Svg):
    def actors(self, items, top=48, bottom=None):
        self.lx = {}
        bottom = bottom or self.h - 88
        for key, x, kind, tag, name, sub in items:
            self.lx[key] = x
            self.raw(f'<line x1="{x}" y1="{top + 64}" x2="{x}" y2="{bottom}" stroke="rgba(45,49,66,0.20)" stroke-width="1" stroke-dasharray="3,3"/>', "zones")
            self.node(x - 88, top, 176, 64, kind, tag, name, [sub])

    def msg(self, y, a, b, text, color="muted", dashed=False, open_marker=False, width=1.2, lx=None):
        x1, x2 = self.lx[a], self.lx[b]
        d = 1 if x2 > x1 else -1
        self.path(f"M {x1 + 4 * d},{y} H {x2 - 6 * d}", color, dashed=dashed, open_marker=open_marker, width=width)
        self.label(lx if lx is not None else (x1 + x2) / 2, y, text, color)

    def selfmsg(self, y, a, text, h=24):
        x = self.lx[a]
        self.path(f"M {x + 4},{y} H {x + 36} Q {x + 44},{y} {x + 44},{y + 8} V {y + h - 8} Q {x + 44},{y + h} {x + 36},{y + h} H {x + 6}")
        w = r4(tw(text) * 1.06 + 8)
        self.labels.append(f'<rect x="{x + 52}" y="{y + h / 2 - 8}" width="{w}" height="12" rx="2" fill="{PAPER}"/>'
                           f'<text x="{x + 52 + w / 2}" y="{y + h / 2 + 1}" fill="{MUTED}" font-size="8" font-family="{MONO}" '
                           f'text-anchor="middle" letter-spacing="0.06em">{escape(text)}</text>')

    def act(self, a, y1, y2):
        x = self.lx[a]
        self.raw(f'<rect x="{x - 4}" y="{y1}" width="8" height="{y2 - y1}" fill="rgba(45,49,66,0.06)" stroke="{MUTED}" stroke-width="0.8"/>', "arrows")

    def frame(self, x, y, w, h, op, guards, gx=None):
        self.raw(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="4" fill="rgba(45,49,66,0.02)" stroke="rgba(45,49,66,0.22)" stroke-width="1"/>'
                 f'<rect x="{x}" y="{y}" width="40" height="16" rx="2" fill="{PAPER}" stroke="rgba(45,49,66,0.22)" stroke-width="1"/>'
                 f'<text x="{x + 20}" y="{y + 12}" fill="{MUTED}" font-size="8" font-family="{MONO}" text-anchor="middle" letter-spacing="0.12em">{op}</text>', "zones")
        for gy, g, div in guards:
            if div:
                self.raw(f'<line x1="{x + 8}" y1="{div}" x2="{x + w - 8}" y2="{div}" stroke="rgba(45,49,66,0.20)" stroke-width="1" stroke-dasharray="4,3"/>', "zones")
            self.text(gx if gx is not None else (x + 48 if not div else x + 12), gy, g, size=8, color=MUTED, mono=True, anchor="start", layer="zones")


# ═══════════════════════════════════════════════════════════════════════════
# 02 쓰기
# ═══════════════════════════════════════════════════════════════════════════
def write_flow():
    s = Seq("objstore-write", 1200, 700, "쓰기 — 배정, 복제·소거 코드, 전원 확인",
            "API 서비스가 본문을 8 MiB 스트라이프로 잘라 스트라이프마다 배치 서비스에서 그룹을 배정받아 주 노드에 보내고, 주 노드가 스풀·인코딩해 구성원에 사본이나 조각을 보내며, "
            "전원이 성공하면 메타데이터를 커밋하고 하나라도 실패하면 모두 지우고 그룹 쉼을 건 뒤 다른 그룹으로 다시 시도하는 시퀀스.")
    s.actors([("api", 136, "focal", "API", "API 서비스", "ClusterBlobStore"),
              ("pl", 368, "backend", "CTL", "배치 서비스", "POST /assign"),
              ("pri", 600, "backend", "DN", "주 노드", "복제 0번 · 조각 0"),
              ("mem", 832, "backend", "DN", "나머지 구성원", "부 노드 2 · 조각 k+m−1"),
              ("pg", 1064, "store", "DB", "PostgreSQL", "object_segments")], bottom=616)
    s.act("api", 136, 600); s.act("pri", 220, 520); s.act("mem", 300, 404)
    s.msg(152, "api", "pl", "ASSIGN ?size=", "muted")
    s.msg(184, "pl", "api", "그룹 · 부호 · 구성원", dashed=True, width=1)
    s.msg(220, "api", "pri", "PUT /blobs + SHARDS · CODE", "link", lx=252)
    s.selfmsg(248, "pri", "스풀 · CRC32C · 인코딩 k+m")
    s.msg(300, "pri", "mem", "사본 · 조각 PUT (병렬)", "muted")
    s.selfmsg(320, "mem", "이어 쓰기 + fsync + 매핑 커밋")
    s.frame(56, 360, 1052, 232, "ALT", [(388, "[구성원 전원 성공]", None), (500, "[하나라도 실패]", 476)], gx=152)
    s.msg(404, "mem", "pri", "201", dashed=True, width=1)
    s.msg(432, "pri", "api", "201 blob_id", "accent", width=1.4, lx=484)
    s.msg(460, "api", "pg", "세그먼트 커밋 · 메타데이터 나중", "muted", lx=252)
    s.msg(524, "pri", "api", "502 · 구성원 전부 삭제", dashed=True, width=1, lx=484)
    s.msg(556, "api", "pl", "SUSPECT + group · 쉼 5s", dashed=True, open_marker=True, width=1, lx=252)
    s.text(152, 580, "→ 다른 그룹으로 한 번 더 시도", size=8, color=MUTED, mono=True, anchor="start", layer="labels")
    s.legend(648, [("focal", "API 서비스"), ("backend", "서비스 · 데이터 노드"), ("store", "메타데이터 저장소"),
                   ("link", "blob 요청"), ("accent", "성공 응답"), ("dashed", "응답"), ("open", "비동기 알림")])
    write("02-write", s, "Sequence · 쓰기", "본문을 8 MiB 스트라이프로 잘라 스트라이프마다 이 흐름 · 1 MiB 미만은 3중 복제, 1–4 MiB 는 4+2, 4 MiB 이상은 8+4 — 교재 그림 11 의 '모든 노드 저장 후 응답'", "4.4 · 6.2 · 6.3 · 7.1")


# ═══════════════════════════════════════════════════════════════════════════
# 03 읽기
# ═══════════════════════════════════════════════════════════════════════════
def read_flow():
    s = Seq("objstore-read", 1200, 660, "읽기 — 세그먼트, 코디네이터, 복원",
            "API 서비스가 PostgreSQL 에서 세그먼트를 찾아 그룹의 아무 구성원(코디네이터)에 Range 요청을 보내고, 코디네이터가 데이터 조각을 모으되 "
            "닿지 못한 조각은 다른 조각으로 복원하고 배치 서비스에 의심을 알린 뒤 원래 바이트를 돌려주는 시퀀스.")
    s.actors([("api", 136, "focal", "API", "API 서비스", "Range → 세그먼트"),
              ("pg", 368, "store", "DB", "PostgreSQL", "object_segments"),
              ("co", 600, "backend", "DN", "코디네이터", "그룹의 아무 구성원"),
              ("own", 832, "backend", "DN", "조각 주인들", "raw 조각 읽기"),
              ("pl", 1064, "backend", "CTL", "배치 서비스", "POST /suspect")], bottom=580)
    s.act("api", 136, 572); s.act("co", 212, 564)
    s.msg(152, "api", "pg", "객체 → 세그먼트")
    s.msg(180, "pg", "api", "(그룹, blob, 범위)", dashed=True, width=1)
    s.msg(212, "api", "co", "GET Range + SHARDS · CODE", "link", lx=252)
    s.msg(248, "co", "own", "데이터 조각 k개 범위")
    s.frame(480, 276, 680, 252, "ALT", [(304, "[모두 닿음]", None), (380, "[닿지 못한 조각]", 356)], gx=616)
    s.msg(336, "own", "co", "조각 + SHARD-INDEX 확인", dashed=True, width=1)
    s.msg(412, "co", "own", "다른 조각 k개 (패리티 포함)")
    s.selfmsg(432, "co", "리드-솔로몬 복원", h=28)
    s.msg(500, "co", "pl", "연결 실패 보고", dashed=True, open_marker=True, width=1, lx=948)
    s.msg(556, "co", "api", "원래 바이트 스트림", "accent", width=1.4, lx=484)
    s.legend(608, [("focal", "API 서비스"), ("backend", "서비스 · 데이터 노드"), ("store", "메타데이터 저장소"),
                   ("link", "blob 요청"), ("accent", "응답 본문"), ("dashed", "응답"), ("open", "비동기 알림")])
    write("03-read", s, "Sequence · 읽기", "복제는 사본 하나에서 읽고, 소거 코드는 코디네이터가 조각을 모은다 — 조각이 성하면 복원 없이 Range 가 조각에서 바로", "6.3 · 7.1 · 8.2")


# ═══════════════════════════════════════════════════════════════════════════
# 04 장애·복구·재균형 — 그룹 자리 하나의 상태
# ═══════════════════════════════════════════════════════════════════════════
def seat_states():
    s = Svg("objstore-seat", 1200, 640, "그룹 자리의 상태 — 감지, 대체, 재균형",
            "그룹 구성원 자리 하나가 정상, 의심, 다운, 대체 채움, 옮기는 중, 옛 구성원 정리 상태를 오가는 조건과 동작을 보여 주는 상태도.")

    def state(x, y, w, h, name, sub, kind="backend"):
        fill, stroke, *_ = KIND[kind]
        s.raw(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="8" fill="{PAPER}"/>'
              f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="8" fill="{fill}" stroke="{stroke}" stroke-width="1"/>')
        s.text(x + w / 2, y + h / 2 - 2, name, size=12, color=INK, weight="600")
        s.text(x + w / 2, y + h / 2 + 14, sub, size=9, color=MUTED, mono=True)

    # 상태 좌표
    IN = (480, 264, 240, 72)      # InSync
    SU = (160, 104, 200, 64)      # 의심
    DN = (160, 424, 200, 64)      # 다운
    SY = (480, 488, 240, 64)      # 대체 채움(Syncing)
    MV = (840, 104, 200, 64)      # 옮기는 중
    FM = (840, 424, 200, 64)      # 옛 구성원

    # 시작점
    s.raw(f'<circle cx="600" cy="196" r="6" fill="{INK}"/>')
    s.path("M 600,202 V 260")
    s.vlabel(600, 232, "그룹 생성", side="right")

    # InSync → 의심 (왼쪽 위) / 의심 → InSync
    s.path("M 480,284 H 268 Q 260,284 260,276 V 172")
    s.label(380, 284, "연결 실패 보고 [탐침 실패]")
    s.path("M 360,128 H 512 Q 520,128 520,136 V 260", dashed=True, width=1)
    s.label(440, 128, "다음 하트비트", above=True)
    # 의심 → 다운
    s.path("M 200,168 V 420")
    s.vlabel(200, 300, "하트비트 15s 없음", side="left")
    # InSync → 다운
    s.path("M 480,316 H 300 Q 292,316 292,324 V 420")
    s.label(388, 316, "하트비트 15s 없음", above=False)
    # 다운 → InSync (복귀)
    s.path("M 360,448 H 532 Q 540,448 540,440 V 340", dashed=True, width=1)
    s.label(448, 448, "복귀 [5분 안]", above=True)
    # 다운 → 대체 채움
    s.path("M 260,488 V 512 Q 260,520 268,520 H 476", "accent", width=1.4)
    s.label(372, 520, "5분 초과 → 대체 노드 지정", "accent", above=False)
    # 대체 채움 → InSync
    s.path("M 660,488 V 340")
    s.vlabel(660, 412, "채움 완료 · 복제 1× / 재구성 k×")
    # InSync → 옮기는 중
    s.path("M 720,284 H 932 Q 940,284 940,276 V 172")
    s.label(816, 284, "몰린 그룹 [m(n) > ⌈M/N⌉]")
    # 옮기는 중 → 옛 구성원
    s.path("M 1000,168 V 420")
    s.vlabel(1000, 300, "직접 복사 1× 완료")
    # 옮기는 중 → InSync (새 노드가 자리를 넘겨받음)
    s.path("M 840,128 H 688 Q 680,128 680,136 V 260", dashed=True, width=1)
    s.label(760, 128, "자리 → 새 노드", above=True)
    # 대체 채움 → 옛 구성원 (돌아온 옛 노드)
    s.path("M 720,520 H 932 Q 940,520 940,512 V 492")
    s.label(828, 520, "옛 노드 복귀 → drop_groups", above=False)

    state(*IN, "정상 (InSync)", "읽기 · 쓰기 대상", "focal")
    state(*SU, "의심", "쓰기 제외 · 읽기 뒤로")
    state(*DN, "다운", "하트비트 없음")
    state(*SY, "대체 채움 (Syncing)", "새 노드가 자리를 채움")
    state(*MV, "옮기는 중", "옛 노드가 계속 읽기 · 쓰기 제외")
    state(*FM, "옛 구성원", "그 그룹 데이터 삭제")

    s.text(160, 584, "* 의심은 쓰기 배정·읽기 순서에만 쓴다 — 대체는 하트비트만 본다.  * 쓰기 실패는 노드가 아니라 그룹을 5초 쉬게 한다(그룹 쉼).",
           size=9, color=MUTED, mono=True, anchor="start")
    s.legend(612, [("focal", "정상 상태"), ("backend", "다른 상태"), ("muted", "전이"), ("dashed", "되돌아감"), ("accent", "고장 대체")])
    write("04-recovery", s, "State machine · 장애와 복구", "그룹 구성원 자리 하나를 따라가면 감지(8.1–8.3)·대체(8.4)·재균형(9)이 한 그림이 된다", "8 · 9")


# ═══════════════════════════════════════════════════════════════════════════
# 05 데이터 노드 저장 엔진
# ═══════════════════════════════════════════════════════════════════════════
def storage_engine():
    s = Svg("objstore-engine", 1200, 580, "데이터 노드 저장 엔진 — 볼륨, needle, 매핑",
            "본문을 스풀하며 CRC 를 계산하고, 쓰기 볼륨 N개 중 needle 이 들어가는 가장 찬 볼륨을 골라 이어 쓰고 fsync 한 뒤 "
            "SQLite 매핑을 커밋하며, 가득 찬 볼륨은 봉인되어 압축과 스크러버가 관리하는 저장 엔진 흐름도.")
    s.zone(24, 56, 1152, 228, "WRITE PATH")
    s.zone(24, 324, 1152, 140, "SEALED · BACKGROUND")

    # 쓰기 경로
    s.path("M 200,160 H 244", "link"); s.label(222, 160, "PUT", "link")
    s.path("M 408,160 H 452")
    s.path("M 632,160 H 676", "accent", width=1.4)
    s.path("M 952,160 H 996"); s.label(974, 160, "fsync")
    # 봉인 · 압축 · 스크럽
    s.path("M 880,232 V 364"); s.vlabel(880, 300, "1 GiB → 봉인")
    s.path("M 680,400 H 556"); s.label(618, 400, "쓰레기 ≥ 50%")
    s.path("M 464,368 V 308 Q 464,300 472,300 H 736 Q 744,300 744,292 V 236", dashed=True, width=1)
    s.label(600, 300, "살아 있는 needle → 쓰기 볼륨", above=False)
    s.path("M 952,400 H 996"); s.label(974, 400, "CRC")

    s.node(40, 128, 160, 64, "input", "IN", "blob 본문", ["사본 · 조각"])
    s.node(248, 128, 160, 64, "backend", "1", "스풀", ["tmp/ · CRC32C"])
    s.node(456, 112, 176, 96, "backend", "2", "볼륨 고르기", ["acquireVolume", "들어가는 것 중 가장 찬 볼륨", "온 순서(FIFO)"])
    # 쓰기 볼륨 N개 (focal)
    s.raw(f'<rect x="680" y="88" width="272" height="144" rx="6" fill="{PAPER}"/>'
          f'<rect x="680" y="88" width="272" height="144" rx="6" fill="rgba(235,108,54,0.08)" stroke="{ACCENT}" stroke-width="1"/>'
          f'<rect x="688" y="96" width="20" height="12" rx="2" fill="transparent" stroke="rgba(235,108,54,0.50)" stroke-width="0.8"/>')
    s.text(698, 105, "3", size=7, color=ACCENT, mono=True)
    s.text(816, 108, "쓰기 볼륨 N개 — 이어 쓰기", size=12, color=INK, weight="600")
    s.text(816, 124, "N = 코어 ≤ 2 면 코어 수, 그 위 ⌈log2⌉ · 지금 2", size=8, color=MUTED, mono=True)
    for i, widths in enumerate([[24, 40, 16, 32, 44], [24, 40, 16]]):
        y = 136 + i * 36
        s.raw(f'<rect x="696" y="{y}" width="240" height="28" rx="3" fill="#ffffff" stroke="{MUTED}" stroke-width="0.8"/>')
        x = 700
        for j, w in enumerate(widths):
            s.raw(f'<rect x="{x}" y="{y + 4}" width="{w}" height="20" rx="2" fill="rgba(45,49,66,{0.08 + 0.06 * (j % 2):.2f})" '
                  f'stroke="rgba(45,49,66,0.30)" stroke-width="0.6"/>')
            x += w + 4
        s.raw(f'<rect x="{x}" y="{y + 4}" width="{932 - x}" height="20" rx="2" fill="none" stroke="rgba(235,108,54,0.50)" '
              f'stroke-width="0.8" stroke-dasharray="3,2"/>')
    s.text(816, 222, "needle = 헤더(id·그룹·조각 정보) · data · crc32c", size=8, color=MUTED, mono=True)
    s.node(1000, 128, 160, 64, "store", "4", "data.db 커밋", ["blobs + volumes.size"])
    s.text(1080, 216, "커밋 = 저장 완료 → 201", size=9, color=ACCENT, mono=True)
    s.text(1080, 232, "(SQLite WAL 은 색인만)", size=8, color=MUTED, mono=True)

    # 아래 줄
    s.node(40, 360, 296, 80, "external", "NOTE", "충돌 복구", ["기동 시 파일 > volumes.size 면", "커밋 안 된 꼬리를 잘라 낸다"], dashed=True)
    s.node(376, 368, 176, 64, "backend", "GC", "압축", ["moveBatch · 위치만 갱신"])
    s.node(680, 368, 272, 64, "store", "VOL", "봉인 볼륨", ["읽기 전용 · pread · 은퇴 후 삭제"])
    s.node(1000, 368, 160, 64, "backend", "CHK", "스크러버", ["24h · 손상 → 내주지 않음"])

    s.legend(500, [("focal", "핵심 — 쓰기 볼륨"), ("backend", "단계 · 작업"), ("store", "저장"), ("input", "입력"),
                   ("accent", "이어 쓰기"), ("muted", "흐름"), ("dashed", "되돌아감")])
    write("05-storage-engine", s, "Data flow · 데이터 노드", "교재 「여러 작은 객체를 큰 파일 하나에」 + 「코어마다 쓰기 파일」 + 「객체 찾기」", "3")


if __name__ == "__main__":
    overview()
    write_flow()
    read_flow()
    seat_states()
    storage_engine()
    print("ok", sorted(p.name for p in OUT.glob("*.html")))
