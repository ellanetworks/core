#!/bin/sh
set -eu

OUT="$1"
LIB=/usr/lib/softhsm/libsofthsm2.so

mkdir -p "${OUT}/etc/ella-core" "${OUT}/usr/lib/softhsm"

for hsm in cluster other; do
    conf="/etc/softhsm-${hsm}.conf"
    mkdir -p "/var/lib/softhsm/${hsm}"
    printf 'directories.tokendir = /var/lib/softhsm/%s\nobjectstore.backend = file\nlog.level = ERROR\n' "${hsm}" > "${conf}"
    SOFTHSM2_CONF="${conf}" softhsm2-util --init-token --free --label ella --pin 1234 --so-pin 123456
    SOFTHSM2_CONF="${conf}" pkcs11-tool --module "${LIB}" --token-label ella --login --pin 1234 \
        --keygen --key-type AES:32 --label ella-core --sensitive
    mkdir -p "${OUT}/var/lib/softhsm"
    cp -a "/var/lib/softhsm/${hsm}" "${OUT}/var/lib/softhsm/${hsm}"
    cp "${conf}" "${OUT}${conf}"
done

cp -L "${LIB}" "${OUT}${LIB}"

ldd "${LIB}" | awk '/=> \//{print $3}' | while read -r dep; do
    case "$(basename "${dep}")" in
        libc.so.*|libm.so.*|ld-linux*) continue ;;
    esac
    mkdir -p "${OUT}$(dirname "${dep}")"
    cp -L "${dep}" "${OUT}${dep}"
done

printf '1234\n' > "${OUT}/etc/ella-core/hsm.pin"
chmod 0600 "${OUT}/etc/ella-core/hsm.pin"
