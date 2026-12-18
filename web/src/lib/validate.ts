// 与 openapi.yaml 中 createMachine / createPingTarget 的校验规则一致;只为了尽早提示,最终以服务端为准。

export const NAME_MAX = 50;

/** 去掉首尾空白后的 Unicode 字符数。 */
export const nameLength = (value: string) => [...value.trim()].length;

export function nameError(value: string, emptyMessage: string) {
  const length = nameLength(value);
  if (length === 0) return emptyMessage;
  return length > NAME_MAX ? `名称不能超过 ${NAME_MAX} 个字符` : undefined;
}

const IPV4 = /^(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(?:\.(?!$)|$)){4}$/;
const DOMAIN_LABEL = /^[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?$/i;

function isIpv6(value: string) {
  if (!/^[\da-f:.]+$/i.test(value)) return false;
  try {
    new URL(`http://[${value}]`);
    return true;
  } catch {
    return false;
  }
}

/** 合法的 IPv4、不带方括号和端口的 IPv6,或 RFC 1123 域名。 */
export function isValidAddress(value: string) {
  if (value.includes(':')) return isIpv6(value);
  const labels = value.split('.');
  // 最后一段全是数字的只可能是 IPv4,`256.1.1.1` 不能当作域名放行
  if (/^\d+$/.test(labels[labels.length - 1])) return IPV4.test(value);
  return value.length <= 253 && labels.every((label) => DOMAIN_LABEL.test(label));
}

export const isValidPort = (value: string) => /^\d{1,5}$/.test(value) && Number(value) >= 1 && Number(value) <= 65535;
