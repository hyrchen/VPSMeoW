"""生成 MeoW 推送图标（216×216 PNG）。

一套扁平风格：圆角方形底 + 白色图形。以 4 倍尺寸绘制后缩小，得到平滑边缘。
运行：python assets/icons/make_icons.py
"""
from pathlib import Path

from PIL import Image, ImageDraw, ImageFilter, ImageFont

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
PINK = (255, 170, 150)
EYE = (40, 30, 28)
WHISKER = (230, 200, 190)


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


def soft(mask, r):
    """模糊后二值化，把多边形尖角磨圆；r 为相对画布的模糊半径。"""
    return mask.filter(ImageFilter.GaussianBlur(r * W)).point(lambda v: 255 if v > 128 else 0)


def fill_mask(im, mask, color):
    im.paste(Image.new("RGBA", im.size, color), (0, 0), mask)


def system_icon():
    """系统：白色猫头——粉色内耳、高光大眼、ω 嘴与胡须。"""
    im, _ = canvas(ORANGE)
    # 头部：椭圆脸 + 两只耳朵，整体磨圆
    head = Image.new("L", (W, W), 0)
    dh = ImageDraw.Draw(head)
    dh.ellipse(box(0.5, 0.56, 0.62, 0.52), fill=255)
    dh.polygon([p(0.21, 0.54), p(0.22, 0.16), p(0.40, 0.34)], fill=255)
    dh.polygon([p(0.79, 0.54), p(0.78, 0.16), p(0.60, 0.34)], fill=255)
    fill_mask(im, soft(head, 0.018), WHITE)
    # 内耳
    inner = Image.new("L", (W, W), 0)
    di = ImageDraw.Draw(inner)
    di.polygon([p(0.255, 0.43), p(0.25, 0.235), p(0.38, 0.35)], fill=255)
    di.polygon([p(0.745, 0.43), p(0.75, 0.235), p(0.62, 0.35)], fill=255)
    fill_mask(im, soft(inner, 0.012), PINK)
    d = ImageDraw.Draw(im)
    # 眼睛 + 高光
    for x in (0.39, 0.61):
        d.ellipse(box(x, 0.55, 0.095, 0.11), fill=EYE)
        d.ellipse(box(x + 0.018, 0.53, 0.032, 0.032), fill=WHITE)
    # 鼻子与 ω 嘴
    cy, lw = 0.635, int(W * 0.013)
    d.polygon([p(0.47, cy - 0.015), p(0.53, cy - 0.015), p(0.5, cy + 0.02)], fill=ORANGE)
    d.arc(box(0.465, cy + 0.035, 0.07, 0.06), 20, 160, fill=ORANGE, width=lw)
    d.arc(box(0.535, cy + 0.035, 0.07, 0.06), 20, 160, fill=ORANGE, width=lw)
    d.line([p(0.5, cy + 0.02), p(0.5, cy + 0.06)], fill=ORANGE, width=lw)
    # 胡须
    for side in (-1, 1):
        for dy, slope in ((-0.02, -0.03), (0.025, 0.02)):
            y = 0.655 + dy
            d.line([p(0.5 + side * 0.17, y), p(0.5 + side * 0.30, y + slope)], fill=WHISKER, width=int(W * 0.014))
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
