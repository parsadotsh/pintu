// WebAuthn helpers shared by the request page, the phone page and the
// connect page: conversion between the server's JSON (base64url) and the
// browser API's ArrayBuffers, and plain-language errors.

export const b64uToBuf = (s) => {
  s = s.replace(/-/g, "+").replace(/_/g, "/");
  const bin = atob(s + "===".slice((s.length + 3) % 4));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0)).buffer;
};
export const bufToB64u = (buf) => {
  let bin = "";
  for (const b of new Uint8Array(buf)) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
};

export const passkeysSupported = () => !!(window.PublicKeyCredential && navigator.credentials);

export async function createPasskey(options) {
  const pk = options.publicKey;
  pk.challenge = b64uToBuf(pk.challenge);
  pk.user.id = b64uToBuf(pk.user.id);
  for (const c of pk.excludeCredentials || []) c.id = b64uToBuf(c.id);
  const cred = await navigator.credentials.create({ publicKey: pk });
  return {
    id: cred.id, rawId: bufToB64u(cred.rawId), type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: bufToB64u(cred.response.clientDataJSON),
      attestationObject: bufToB64u(cred.response.attestationObject),
      transports: cred.response.getTransports ? cred.response.getTransports() : [],
    },
  };
}

export async function usePasskey(options) {
  const pk = options.publicKey;
  pk.challenge = b64uToBuf(pk.challenge);
  for (const c of pk.allowCredentials || []) c.id = b64uToBuf(c.id);
  const cred = await navigator.credentials.get({ publicKey: pk });
  return {
    id: cred.id, rawId: bufToB64u(cred.rawId), type: cred.type,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: bufToB64u(cred.response.clientDataJSON),
      authenticatorData: bufToB64u(cred.response.authenticatorData),
      signature: bufToB64u(cred.response.signature),
      userHandle: cred.response.userHandle ? bufToB64u(cred.response.userHandle) : undefined,
    },
  };
}

export function passkeyError(e) {
  if (e && e.name === "NotAllowedError") return "Cancelled, or this device has no Sesame passkey. Try again, or approve another way.";
  if (e && e.name === "InvalidStateError") return "This device already has a Sesame passkey.";
  if (e && e.name === "SecurityError") return "Passkeys don't work on this address.";
  return (e && e.message) || "Something went wrong. Try again.";
}
