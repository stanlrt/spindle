# expect WANT GOT fails if the two texts differ.
expect() { [ "$1" = "$2" ] || { echo "want $1, got $2"; return 1; }; }
