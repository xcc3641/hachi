import sys
ORANGE="#E8692E"; CREAM="#FFF3E3"; INK="#1E2230"

def glyph(simple=False):
    sil = "M256,630 Q256,560 270,500 L330,252 L478,414 L546,414 L694,252 L754,500 Q768,560 768,630 L768,676 Q768,816 628,816 L396,816 Q256,816 256,676 Z"
    head_d = sil
    ears = ""
    inner = ('<path d="M300,424 L338,300 L430,412 Z" fill="%s" stroke="%s" stroke-width="20" stroke-linejoin="round"/>'
             '<path d="M724,424 L686,300 L594,412 Z" fill="%s" stroke="%s" stroke-width="20" stroke-linejoin="round"/>') % (CREAM,CREAM,CREAM,CREAM)
    mask = "M220,700 C220,610 300,580 392,594 C456,604 492,644 512,690 C532,644 568,604 632,594 C724,580 804,610 804,700 L804,880 L220,880 Z"
    ew = 30 if not simple else 44
    eyes = ('<path d="M362,566 L430,566 M594,566 L662,566" stroke="%s" stroke-width="%d" stroke-linecap="round" fill="none"/>') % (INK, ew)
    nose = '<path d="M462,698 Q512,680 562,698 Q566,716 540,736 L524,748 Q512,756 500,748 L484,736 Q458,716 462,698 Z" fill="%s"/>' % INK
    mouth = '<path d="M512,752 L512,772 M458,782 Q488,812 512,778 Q536,812 566,782" stroke="%s" stroke-width="18" stroke-linecap="round" stroke-linejoin="round" fill="none"/>' % INK
    parts = [
        '<clipPath id="mc"><path d="%s"/></clipPath>' % mask,
        '<path d="%s" fill="%s" stroke="%s" stroke-width="40" stroke-linejoin="round"/>' % (head_d, ORANGE, ORANGE),
        '<path d="%s" fill="%s" stroke="%s" stroke-width="40" stroke-linejoin="round" clip-path="url(#mc)"/>' % (head_d, CREAM, CREAM), '' if simple else inner,
        '' if simple else '<ellipse cx="398" cy="506" rx="30" ry="20" fill="%s"/><ellipse cx="626" cy="506" rx="30" ry="20" fill="%s"/>' % (CREAM, CREAM),
        eyes, nose, '' if simple else mouth]
    return "".join(parts)

# glyph bbox approx x 240..784, y 184..850 -> center (512,517), size 544x666
def place(scale, cx=512, cy=512, simple=False):
    gx, gy = 512, 533
    return '<g transform="translate(%g,%g) scale(%g) translate(%g,%g)">%s</g>' % (cx, cy, scale, -gx, -gy, glyph(simple))

def svg(body, defs=""):
    return '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024" width="1024" height="1024">%s%s</svg>\n' % (defs, body)

out = {}
# transparent mark: glyph fills ~ 80% height
out["hachi-logo.svg"] = svg(place(1.4))
out["hachi-logo-solid.svg"] = svg('<rect width="1024" height="1024" fill="%s"/>' % INK + place(1.15, cy=530))
# macOS app icon: 824 tile at 100, r=185, glyph inside
shadow = '<defs><filter id="s" x="-10%" y="-10%" width="120%" height="125%"><feGaussianBlur in="SourceAlpha" stdDeviation="14"/><feOffset dy="12"/><feComponentTransfer><feFuncA type="linear" slope="0.28"/></feComponentTransfer><feMerge><feMergeNode/><feMergeNode in="SourceGraphic"/></feMerge></filter></defs>'
tile = '<rect x="100" y="100" width="824" height="824" rx="185" ry="185" fill="%s" filter="url(#s)"/>' % INK
out["hachi-appicon.svg"] = svg(tile + place(0.95, cy=526), shadow)
tile2 = '<rect x="100" y="100" width="824" height="824" rx="185" ry="185" fill="%s" filter="url(#s)"/>' % INK
out["hachi-appicon-small.svg"] = svg(tile2 + place(1.0, cy=526, simple=True), shadow)
# favicon: full-bleed rounded tile, simplified glyph
out["favicon.svg"] = svg('<rect width="1024" height="1024" rx="224" fill="%s"/>' % INK + place(1.32, cy=540, simple=True))
out["favicon-full.svg"] = svg('<rect width="1024" height="1024" rx="224" fill="%s"/>' % INK + place(1.32, cy=540))
out["apple-touch.svg"] = svg('<rect width="1024" height="1024" fill="%s"/>' % INK + place(1.15, cy=530))
for k,v in out.items(): open(k,"w").write(v)
