# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 Pooya Parsa <pooya@pi0.io>
# strip_header FILE: FILE without its header (see the top) on stdout; fails
# when FILE has none.
strip_header() {
	awk '
		NR == 1 && /^#!/ { print; next }
		state == 0 && /^(#|\/\/)( |$)/ { hdr = 1; next }
		state == 0 && hdr && /^$/ { state = 1; next }
		state == 0 { exit 1 }
		{ print }
		END { if (!state) exit 1 }' "$1"
}

# install_tree SRC DEST
install_tree() {
	local src=$1 dest=$2 f
	[ -d "$src" ] || { echo "install_tree: no $src" >&2; return 1; }
	while IFS= read -r -d '' f; do
		case $f in *.license) continue ;; esac
		mkdir -p "$dest/$(dirname "$f")"
		if [ -L "$src/$f" ]; then
			ln -sfn "$(readlink "$src/$f")" "$dest/$f"
		elif [ -e "$src/$f.license" ]; then
			cat "$src/$f" > "$dest/$f"
		else
			strip_header "$src/$f" > "$dest/$f" ||
				{ echo "install_tree: $src/$f has no header block (SPDX lines, then an empty line)" >&2; return 1; }
		fi
		[ -L "$src/$f" ] || if [ -x "$src/$f" ]; then chmod 755 "$dest/$f"; else chmod 644 "$dest/$f"; fi
	done < <(cd "$src" && find . \( -type f -o -type l \) -printf '%P\0' | sort -z)
}
