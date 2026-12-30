#!/bin/sh
# Regenerates the archive fixtures in this folder. Every payload is synthetic.
# Needs rar (a 6.x release, which can still write the RAR4 format), 7z, zip,
# par2 and python3. Run on a case-sensitive file system:
#
#   sh generate.sh /path/to/output
#
# With a second argument "current" it only writes single/packed7.rar, using
# whatever rar release is installed, to cover archives from current versions:
#
#   sh generate.sh /path/to/output current
set -eu
export LANG=C.UTF-8 LC_ALL=C.UTF-8
out=${1:?output folder}
src=$(mktemp -d)
mkdir -p "$out"
cd "$src"

python3 - <<'PY'
import random
random.seed(20260101)
open("payload.bin", "wb").write(bytes(random.getrandbits(8) for _ in range(6000)))
open("notes.txt", "w").write("synthetic fixture text\n" * 40)
open("disc.iso", "wb").write(b"\x00" * 32768 + b"\x01CD001\x01" + bytes(random.getrandbits(8) for _ in range(2000)))
PY

mk() { mkdir -p "$out/$1"; }

if [ "${2:-}" = current ]; then
	mk single
	rar a -idq -m5 "$out/single/packed7.rar" payload.bin notes.txt
	exit 0
fi
sha256sum payload.bin notes.txt disc.iso > "$out/sources.sha256"

# Single-volume archives, both formats, stored and compressed.
mk single
rar a -idq -ma5 -m0 "$out/single/stored5.rar" payload.bin notes.txt
rar a -idq -ma5 -m5 "$out/single/packed5.rar" payload.bin notes.txt
rar a -idq -ma4 -m0 "$out/single/stored4.rar" payload.bin notes.txt
rar a -idq -ma4 -m5 "$out/single/packed4.rar" payload.bin notes.txt

# Multi-volume sets: new-style names (both formats) and old-style names.
mk parts5 && rar a -idq -ma5 -m0 -v2k "$out/parts5/set.rar" payload.bin notes.txt
mk parts4 && rar a -idq -ma4 -m0 -v2k "$out/parts4/set.rar" payload.bin notes.txt
mk old4 && rar a -idq -ma4 -m0 -vn -v2k "$out/old4/set.rar" payload.bin notes.txt

# Solid archive of many small files.
mkdir many && i=0
while [ $i -lt 150 ]; do printf 'file %03d\n' $i > "many/f$(printf %03d $i).txt"; i=$((i+1)); done
mk solid && rar a -idq -ma5 -m5 -s -r "$out/solid/many5.rar" many
rar a -idq -ma4 -m5 -s -r "$out/solid/many4.rar" many

# Encryption: file data only, and headers too.
mk locked
rar a -idq -ma5 -m0 -pfixture-pass "$out/locked/data5.rar" payload.bin
rar a -idq -ma5 -m0 -hpfixture-pass "$out/locked/headers5.rar" payload.bin
rar a -idq -ma4 -m0 -pfixture-pass "$out/locked/data4.rar" payload.bin
rar a -idq -ma4 -m0 -hpfixture-pass "$out/locked/headers4.rar" payload.bin
rar a -idq -ma5 -m0 -v2k -hpfixture-pass "$out/locked/vol5.rar" payload.bin

# Archives inside archives.
rar a -idq -ma5 -m0 inner.rar payload.bin
zip -q -0 inner.zip notes.txt
mk nested
rar a -idq -ma5 -m0 "$out/nested/rar_in_rar.rar" inner.rar
rar a -idq -ma5 -m0 "$out/nested/zip_in_rar.rar" inner.zip
rar a -idq -ma5 -m5 "$out/nested/iso_in_rar.rar" disc.iso

# Awkward names.
mkdir names names/Sub names/sub
printf 'upper\n' > names/Readme.TXT
printf 'lower\n' > names/readme.txt
printf 'a\n' > names/Sub/one.txt
printf 'b\n' > names/sub/two.txt
printf 'unicode\n' > "names/ünïcødé 映画 🎬.txt"
printf 'long\n' > "names/$(python3 -c 'print("L"*240)').txt"
mk names && (cd names && rar a -idq -ma5 -m0 -r "$out/names/names5.rar" .)

# A symbolic link stored as a link.
ln -s /etc/hostname link-to-host
mk hostile && rar a -idq -ma5 -m0 -ol "$out/hostile/symlink5.rar" link-to-host notes.txt

# Highly compressible data, for the size-ratio ceiling.
python3 -c 'open("zeros.bin","wb").write(b"\0"*(16<<20))'
rar a -idq -ma5 -m5 "$out/hostile/ratio5.rar" zeros.bin
7z a -bso0 -bsp0 -mx=9 "$out/hostile/ratio.7z" zeros.bin

# Fake-release shapes.
printf 'MZ synthetic, not a program\n' > setup.exe
printf 'Visit the site for the password\n' > password.txt
rar a -idq -ma5 -m0 -pnobody-knows locked-inner.rar payload.bin
mk fake
rar a -idq -ma5 -m0 "$out/fake/only_exe.rar" setup.exe
rar a -idq -ma5 -m0 "$out/fake/locked_inner.rar" locked-inner.rar password.txt

# 7z: plain, split, encrypted data, encrypted headers.
mk sevenzip
7z a -bso0 -bsp0 "$out/sevenzip/plain.7z" payload.bin notes.txt
7z a -bso0 -bsp0 -mx=0 -v2k "$out/sevenzip/split.7z" payload.bin notes.txt
7z a -bso0 -bsp0 -pfixture-pass "$out/sevenzip/data.7z" payload.bin
7z a -bso0 -bsp0 -pfixture-pass -mhe=on "$out/sevenzip/headers.7z" payload.bin

# Recovery data for the RAR5 multi-volume set.
mk par2 && cp "$out"/parts5/set.part*.rar "$out/par2/"
(cd "$out/par2" && par2 create -q -q -s512 -r40 -n2 set.par2 set.part*.rar)
# Recovery set that also protects the file inside the volumes, which is not posted, with too
# few recovery blocks to rebuild it.
mk par2extra && cp "$out"/parts5/set.part*.rar payload.bin "$out/par2extra/"
(cd "$out/par2extra" && par2 create -q -q -s512 -c4 -n1 set.par2 payload.bin set.part*.rar && rm payload.bin)

rm -r "$src"
