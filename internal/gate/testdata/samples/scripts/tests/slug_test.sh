. ./lib/slug.sh
. ./deps/expect.sh

test_words() { expect export-reports "$(slug 'Export Reports')"; }

test_signs_at_the_ends() { expect as-csv "$(slug '(As CSV!)')"; }
