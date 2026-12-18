/** 复制成功返回 true;接口不可用(如非 HTTPS)或被拒绝时返回 false。 */
export async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}
