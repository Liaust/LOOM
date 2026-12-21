const activityIDBytes = new TextEncoder();

export function validActivityID(value) {
  return typeof value === 'string' && value.length > 0 && value.length <= 256 && value !== '.' && value !== '..' &&
    activityIDBytes.encode(value).length <= 256 && !/[/\\\p{White_Space}\p{Cc}\p{Cf}\p{Cs}]/u.test(value);
}
