import { sha256 } from "./vendor/noble-hashes/sha2.js";

// A File is structured-cloned without loading its entire contents into RAM.
self.onmessage = async ({data: file}) => {
  const hash = sha256.create();
  try {
    for (let offset = 0; offset < file.size; offset += 1048576) {
      const buffer = new Uint8Array(await file.slice(offset, offset + 1048576).arrayBuffer());
      hash.update(buffer);
      buffer.fill(0);
      self.postMessage({bytes: Math.min(file.size, offset + 1048576)});
    }
    const digest = Array.from(hash.digest(), byte => byte.toString(16).padStart(2, "0")).join("");
    self.postMessage({sha256: digest});
  } catch {
    self.postMessage({error: "선택한 파일을 읽을 수 없습니다. 파일 변경 여부와 권한을 확인하세요."});
  } finally { hash.destroy(); }
};
