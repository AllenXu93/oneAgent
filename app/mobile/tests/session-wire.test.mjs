import { decompress } from 'zstdify/decompress'
import { wireCases } from '../../../shared/session-wire.cases.mjs'

wireCases(decompress)
