/** Random ids and tokens for the mock backend, from the browser's own generator. */

export const HEX = "0123456789abcdef";
export const BASE64URL = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

/** `length` random characters of an alphabet of 16, 32 or 64: a byte then picks each one evenly. */
export function randomText(alphabet: string, length: number): string {
  const mask = alphabet.length - 1;
  return Array.from(crypto.getRandomValues(new Uint8Array(length)), (byte) => alphabet[byte & mask]).join("");
}
