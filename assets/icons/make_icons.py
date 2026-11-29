"""生成 MeoW 推送图标（216×216 PNG）。

一套扁平风格：圆角方形底 + 白色图形。以 4 倍尺寸绘制后缩小，得到平滑边缘。
运行：python assets/icons/make_icons.py
"""
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

OUT = Path(__file__).parent
S = 216
K = 4  # 超采样倍数
W = S * K

ORANGE = (217, 72, 15)
GREEN = (22, 128, 61)
RED = (200, 40, 40)
INK = (55, 65, 81)
WHITE = (255, 255, 255)
BLUE = (29, 78, 216)


def canvas(bg):
    im = Image.new("RGBA", (W, W), (0, 0, 0, 0))
    d = ImageDraw.Draw(im)
    d.rounded_rectangle([0, 0, W - 1, W - 1], radius=int(W * 0.22), fill=bg)
    return im, d


def save(im, name):
    im.resize((S, S), Image.LANCZOS).save(OUT / f"{name}.png", optimize=True)


def p(x, y):
    """以 0–1 比例坐标换算到画布像素。"""
    return (x * W, y * W)


def box(cx, cy, w, h):
    """以 0–1 比例坐标描述的矩形（中心点 + 宽高）。"""
    return [(cx - w / 2) * W, (cy - h / 2) * W, (cx + w / 2) * W, (cy + h / 2) * W]


def server(d, cy, color, fill_led):
    """一层机架服务器：圆角条 + 指示灯。"""
    d.rounded_rectangle(box(0.5, cy, 0.56, 0.15), radius=int(W * 0.03), fill=WHITE)
    d.ellipse(box(0.30, cy, 0.05, 0.05), fill=fill_led)
    d.rounded_rectangle(box(0.55, cy, 0.26, 0.035), radius=int(W * 0.015), fill=color)


def stock_icon(name, bg, up):
    """补货 / 售罄：两层服务器 + 右下角角标（上箭头 / 叉号）。"""
    im, d = canvas(bg)
    server(d, 0.33, bg, bg)
    server(d, 0.53, bg, bg)
    # 角标：白底圆 + 彩色符号
    cx, cy, r = 0.70, 0.72, 0.17
    d.ellipse(box(cx, cy, r * 2, r * 2), fill=WHITE)
    lw = int(W * 0.05)
    if up:
        d.line([p(cx, cy + 0.09), p(cx, cy - 0.08)], fill=bg, width=lw)
        d.line([p(cx - 0.075, cy - 0.005), p(cx, cy - 0.085), p(cx + 0.075, cy - 0.005)], fill=bg, width=lw, joint="curve")
    else:
        o = 0.07
        d.line([p(cx - o, cy - o), p(cx + o, cy + o)], fill=bg, width=lw)
        d.line([p(cx - o, cy + o), p(cx + o, cy - o)], fill=bg, width=lw)
    save(im, name)


def digest_icon():
    """简报：报纸——白色纸张，标题条 + 正文线。"""
    im, d = canvas(INK)
    d.rounded_rectangle(box(0.5, 0.52, 0.56, 0.62), radius=int(W * 0.05), fill=WHITE)
    d.rounded_rectangle(box(0.5, 0.33, 0.40, 0.07), radius=int(W * 0.02), fill=ORANGE)
    for i, w in enumerate([0.40, 0.40, 0.28]):
        y = 0.47 + i * 0.09
        d.rounded_rectangle([(0.30) * W, (y - 0.018) * W, (0.30 + w) * W, (y + 0.018) * W], radius=int(W * 0.015), fill=(156, 163, 175))
    save(im, "digest")


def system_icon():
    """系统：VPSMeoW 猫头（与管理页 favicon 同形）。"""
    im, d = canvas(ORANGE)
    # 原 favicon 为 32×32 视窗，这里映射到画布中央 70% 区域。
    def m(x, y):
        return (W * (0.15 + 0.7 * x / 32), W * (0.15 + 0.7 * y / 32))
    head = [m(5, 4), m(11, 10), m(21, 10), m(27, 4), m(27, 18)]
    # 下半部分用椭圆近似 favicon 的圆弧底
    d.polygon(head + [m(5, 18)], fill=WHITE)
    d.ellipse([*m(5, 7), *m(27, 29)], fill=WHITE)
    d.ellipse(box(0.15 + 0.7 * 12 / 32, 0.15 + 0.7 * 17 / 32, 0.7 * 4 / 32, 0.7 * 4 / 32), fill=ORANGE)
    d.ellipse(box(0.15 + 0.7 * 20 / 32, 0.15 + 0.7 * 17 / 32, 0.7 * 4 / 32, 0.7 * 4 / 32), fill=ORANGE)
    d.line([m(14, 22.5), m(18, 22.5)], fill=ORANGE, width=int(W * 0.7 * 1.6 / 32))
    save(im, "system")


def gwvps_icon():
    """国外VPS测评：原站只有 32px favicon，这里用其标志性的红“测”字做高清版。"""
    im, d = canvas(WHITE)
    d.rounded_rectangle([W * 0.02, W * 0.02, W * 0.98, W * 0.98], radius=int(W * 0.2), outline=(229, 231, 235), width=int(W * 0.02))
    font = ImageFont.truetype("C:/Windows/Fonts/msyhbd.ttc", int(W * 0.50))
    d.text(p(0.5, 0.44), "测", font=font, fill=RED, anchor="mm")
    small = ImageFont.truetype("C:/Windows/Fonts/msyhbd.ttc", int(W * 0.15))
    d.text(p(0.5, 0.80), "VPS", font=small, fill=BLUE, anchor="mm")
    save(im, "gwvps")


if __name__ == "__main__":
    stock_icon("restock", GREEN, up=True)
    stock_icon("soldout", RED, up=False)
    digest_icon()
    system_icon()
    gwvps_icon()
    print("done")
