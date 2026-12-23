# dmgbuild settings for baton's release disk image: baton.app on the left, an Applications link on the right, and
# a background with an arrow between them. scripts/release.sh passes app, icon and background with -D.
import os.path

app = defines["app"]
files = [app]
symlinks = {"Applications": "/Applications"}
icon = defines["icon"]
background = defines["background"]

format = "UDZO"
window_rect = ((200, 120), (660, 400))
icon_size = 128
text_size = 13
show_status_bar = False
show_tab_view = False
show_toolbar = False
show_pathbar = False
show_sidebar = False
default_view = "icon-view"
icon_locations = {os.path.basename(app): (170, 190), "Applications": (490, 190)}
# no hide_extensions: it puts Finder info on baton.app, which codesign --strict rejects
