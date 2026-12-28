// Picker paths are intentionally fictitious. No disk or native calls.
export class File {
  constructor(uri) { this.uri = uri; this.exists = uri !== 'fake:expired' }
  base64() { return this.uri === 'fake:first' ? 'iVBORw0KGgo=' : '/9j/AA==' }
}
export const UIImagePickerPreferredAssetRepresentationMode = {}
export function launchImageLibraryAsync() { throw new Error('unexpected picker') }
