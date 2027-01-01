# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.10.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.9.0...v0.10.0) (2027-01-01)


### Features

* **mcp:** rank search_contacts by recent chats and merge duplicates ([#383](https://github.com/verygoodplugins/whatsapp-mcp/issues/383)) ([c8f60cf](https://github.com/verygoodplugins/whatsapp-mcp/commit/c8f60cffa3ecf7de93bd95b7b24eeed8875aaedc))

## [0.9.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.8.0...v0.9.0) (2026-12-29)


### Features

* **mcp:** expose attachment filenames in message results ([#371](https://github.com/verygoodplugins/whatsapp-mcp/issues/371)) ([ee59527](https://github.com/verygoodplugins/whatsapp-mcp/commit/ee59527583ff8fb5ebf0f07a05de7f668243cc81))
* **mcp:** return a signed download URL from download_media ([#312](https://github.com/verygoodplugins/whatsapp-mcp/issues/312)) ([8cd204e](https://github.com/verygoodplugins/whatsapp-mcp/commit/8cd204e55778269a8f8c33161a4e8e64a3c87ec9))


### Bug Fixes

* **bridge:** capture business template documents and allow history backfill from newest ([#367](https://github.com/verygoodplugins/whatsapp-mcp/issues/367)) ([e18aff8](https://github.com/verygoodplugins/whatsapp-mcp/commit/e18aff861872bf15944b13c5984e354c3fa14323))
* **bridge:** create the SQLite databases owner-only ([#368](https://github.com/verygoodplugins/whatsapp-mcp/issues/368)) ([71cd8aa](https://github.com/verygoodplugins/whatsapp-mcp/commit/71cd8aa94779f96fb6690e6ce0aa2197e19b582b))
* **bridge:** fail the send when a mention cannot be parsed ([#372](https://github.com/verygoodplugins/whatsapp-mcp/issues/372)) ([799be39](https://github.com/verygoodplugins/whatsapp-mcp/commit/799be399bc05f18ab4e096f676c973845a4d5d19))
* **bridge:** preserve complete media metadata on partial history replay ([#375](https://github.com/verygoodplugins/whatsapp-mcp/issues/375)) ([bd11881](https://github.com/verygoodplugins/whatsapp-mcp/commit/bd11881975d59bc2fa1d86cdce29b3b0f20d42c2))


### Documentation

* **mcp:** shorten tool descriptions and guide contributors on reuse ([#373](https://github.com/verygoodplugins/whatsapp-mcp/issues/373)) ([29903a5](https://github.com/verygoodplugins/whatsapp-mcp/commit/29903a5a313216ca1e9dfe1ad1e4ca35d439739c))

## [0.8.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.7.0...v0.8.0) (2026-12-24)


### Features

* **bridge:** expose background connection recovery and pairing ([#298](https://github.com/verygoodplugins/whatsapp-mcp/issues/298)) ([9ba921c](https://github.com/verygoodplugins/whatsapp-mcp/commit/9ba921c6c4c6bfbd78d7cd1ce280fe77e4e34f44))


### Bug Fixes

* **bridge:** derive history chat activity from stored message text ([#288](https://github.com/verygoodplugins/whatsapp-mcp/issues/288)) ([2ccf384](https://github.com/verygoodplugins/whatsapp-mcp/commit/2ccf384ce9fbc5241468e71409598a150b6ab3e0))
* **bridge:** exit non-zero when connection attempts are exhausted ([#266](https://github.com/verygoodplugins/whatsapp-mcp/issues/266)) ([8c20f2f](https://github.com/verygoodplugins/whatsapp-mcp/commit/8c20f2f461565d1798de7afc0bf3c21c6cd39ec2))
* **bridge:** only advance chat last_message_time when a message row is stored ([#229](https://github.com/verygoodplugins/whatsapp-mcp/issues/229)) ([6f011f2](https://github.com/verygoodplugins/whatsapp-mcp/commit/6f011f2493ec55d4e1fb9eec653058ebf51d6883))
* **bridge:** preserve shared contact cards as searchable text ([#287](https://github.com/verygoodplugins/whatsapp-mcp/issues/287)) ([dee8154](https://github.com/verygoodplugins/whatsapp-mcp/commit/dee8154a595bf7ff116fb23752a7235471a3f41d))
* **bridge:** preserve supported message text during history sync ([#271](https://github.com/verygoodplugins/whatsapp-mcp/issues/271)) ([c4d05fa](https://github.com/verygoodplugins/whatsapp-mcp/commit/c4d05fae0aecf29acbb43310e9f5ef60f2f3c51d))
* **bridge:** read top-level participant for history-sync group senders ([#171](https://github.com/verygoodplugins/whatsapp-mcp/issues/171)) ([561582f](https://github.com/verygoodplugins/whatsapp-mcp/commit/561582fd13db73ae2d8ec97cd3bd0e357ec88c8e))
* **bridge:** recover when a connected socket is gone ([#342](https://github.com/verygoodplugins/whatsapp-mcp/issues/342)) ([3bea38c](https://github.com/verygoodplugins/whatsapp-mcp/commit/3bea38c36d7754623dfe51416e19e17e1113137d)), refs [#341](https://github.com/verygoodplugins/whatsapp-mcp/issues/341)
* **bridge:** refresh fallback chat names and repair cached self numbers ([#284](https://github.com/verygoodplugins/whatsapp-mcp/issues/284)) ([be5475f](https://github.com/verygoodplugins/whatsapp-mcp/commit/be5475fce97ab4ee6331a111483550423492ae8c))
* **bridge:** update WhatsApp client version ([#370](https://github.com/verygoodplugins/whatsapp-mcp/issues/370)) ([00a1cd3](https://github.com/verygoodplugins/whatsapp-mcp/commit/00a1cd3453dd631ec865c71fa2d243187e791471))
* **ci:** forward Dependabot app credentials ([#321](https://github.com/verygoodplugins/whatsapp-mcp/issues/321)) ([26c6957](https://github.com/verygoodplugins/whatsapp-mcp/commit/26c695714eac2e0227b0dfd29a218edd0cf68e5b))
* **deps:** patch remaining Python dependency vulnerabilities ([#280](https://github.com/verygoodplugins/whatsapp-mcp/issues/280)) ([cca2413](https://github.com/verygoodplugins/whatsapp-mcp/commit/cca2413d8ecf18988c040126fe8a7e64a3b46ebd))
* **launchd:** preserve settings and report actionable WhatsApp alerts ([#299](https://github.com/verygoodplugins/whatsapp-mcp/issues/299)) ([a1af56c](https://github.com/verygoodplugins/whatsapp-mcp/commit/a1af56c43a8e8ec4196f4c65e520a12d44bf79cc))
* **mcp:** anchor contact lookups on the JID user part ([#225](https://github.com/verygoodplugins/whatsapp-mcp/issues/225)) ([2ea6c3b](https://github.com/verygoodplugins/whatsapp-mcp/commit/2ea6c3b7eba98146ddb8cbd64df01e1f54b0f92c))
* **mcp:** clamp pagination lower bounds ([#226](https://github.com/verygoodplugins/whatsapp-mcp/issues/226)) ([44a01c3](https://github.com/verygoodplugins/whatsapp-mcp/commit/44a01c36f4c4b6df9507852ddf947caaf542d284))
* **mcp:** filter resolved names and read paired account identity ([#289](https://github.com/verygoodplugins/whatsapp-mcp/issues/289)) ([ccdd637](https://github.com/verygoodplugins/whatsapp-mcp/commit/ccdd637e5b31597160dca3ef8894c5b5dfda5e6e))
* **mcp:** open the bridge message store with SQLite read-only mode ([#286](https://github.com/verygoodplugins/whatsapp-mcp/issues/286)) ([ba03195](https://github.com/verygoodplugins/whatsapp-mcp/commit/ba0319520b07569d6e4d99dc3fdd6d90e53d4383))
* **mcp:** resolve placeholder and cached self-number chat names ([#285](https://github.com/verygoodplugins/whatsapp-mcp/issues/285)) ([b4c0a44](https://github.com/verygoodplugins/whatsapp-mcp/commit/b4c0a445cfa1a86077a5885ed5f2acf03d8726c8))


### Documentation

* **agents:** make Babysit canonical for PR workflow ([#296](https://github.com/verygoodplugins/whatsapp-mcp/issues/296)) ([5dca7e8](https://github.com/verygoodplugins/whatsapp-mcp/commit/5dca7e8d7325bd72d9ce9ae188c6a86bebf8bf85))

## [0.7.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.6.0...v0.7.0) (2026-09-23)


### Features

* **bridge:** skip status media and add WHATSAPP_AUTO_DOWNLOAD_MEDIA opt-out ([#237](https://github.com/verygoodplugins/whatsapp-mcp/issues/237)) ([23a6cf9](https://github.com/verygoodplugins/whatsapp-mcp/commit/23a6cf9c3f77f5b51d445a56c5c21070d444921b))
* **mcp:** add view_media so media is reachable without a filesystem ([#246](https://github.com/verygoodplugins/whatsapp-mcp/issues/246)) ([bfa2c08](https://github.com/verygoodplugins/whatsapp-mcp/commit/bfa2c08185d910cf11f457266fbbdbb2465994dc))
* **mcp:** transcribe voice notes with configurable providers ([#247](https://github.com/verygoodplugins/whatsapp-mcp/issues/247)) ([b1c45b4](https://github.com/verygoodplugins/whatsapp-mcp/commit/b1c45b4dd79e5a756a0cc19174ec59aa81f860c0))


### Bug Fixes

* **bridge:** document filename leaked the sender's absolute path ([#218](https://github.com/verygoodplugins/whatsapp-mcp/issues/218)) ([143d7a7](https://github.com/verygoodplugins/whatsapp-mcp/commit/143d7a760c12a95b40e4e8f3c588a0d6cfe1f5f3))
* **bridge:** guard resolveLIDChat against a client without a LID store ([#230](https://github.com/verygoodplugins/whatsapp-mcp/issues/230)) ([88ba809](https://github.com/verygoodplugins/whatsapp-mcp/commit/88ba8097c382bfe129add60377a8e5a242d00c9f))
* **bridge:** keep launchd monitor alive when the token file read is denied ([#250](https://github.com/verygoodplugins/whatsapp-mcp/issues/250)) ([4e10737](https://github.com/verygoodplugins/whatsapp-mcp/commit/4e107371bb7b3b9bb304fa9db88f41cbec45d5af))
* **bridge:** persist upload metadata for outbound media ([#221](https://github.com/verygoodplugins/whatsapp-mcp/issues/221)) ([9b82499](https://github.com/verygoodplugins/whatsapp-mcp/commit/9b824994e682b86457c5615c56c79919e1192dd0))
* **bridge:** preserve message ID in text webhooks ([#220](https://github.com/verygoodplugins/whatsapp-mcp/issues/220)) ([e207fd3](https://github.com/verygoodplugins/whatsapp-mcp/commit/e207fd3f422914aeb55c1e905790ee730ca731bf))
* **bridge:** render every rotated pairing QR code ([#243](https://github.com/verygoodplugins/whatsapp-mcp/issues/243)) ([0076aa4](https://github.com/verygoodplugins/whatsapp-mcp/commit/0076aa4cd87e152e76e9a39de52254e69c2f3007))
* **bridge:** skip media downloads when the message row failed to store ([#231](https://github.com/verygoodplugins/whatsapp-mcp/issues/231)) ([8ee9cb6](https://github.com/verygoodplugins/whatsapp-mcp/commit/8ee9cb6f83e86f0f8ebcba4cb44c2cee4f38e6e2))
* **bridge:** tighten store and media permissions to owner-only ([#241](https://github.com/verygoodplugins/whatsapp-mcp/issues/241)) ([a269163](https://github.com/verygoodplugins/whatsapp-mcp/commit/a2691635f0279bc82e23ae430fb33b3c2fa3857c))
* **deps:** bump whatsmeow for companion registration ([#244](https://github.com/verygoodplugins/whatsapp-mcp/issues/244)) ([2de9d0a](https://github.com/verygoodplugins/whatsapp-mcp/commit/2de9d0a59793516aa45478be4e12932353aa1c56))
* **mcp:** remove the converted audio temp file after send ([#227](https://github.com/verygoodplugins/whatsapp-mcp/issues/227)) ([5fc9df2](https://github.com/verygoodplugins/whatsapp-mcp/commit/5fc9df2eef6a17e4c7219dd3b74aaab51eee82a7))


### Documentation

* explain where runtime data is stored and how to relocate it ([#240](https://github.com/verygoodplugins/whatsapp-mcp/issues/240)) ([ce06368](https://github.com/verygoodplugins/whatsapp-mcp/commit/ce0636884732b3270ed18f285b5d15d72b4dd413))

## [0.6.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.5.1...v0.6.0) (2026-08-11)


### Features

* add explicit message read receipts ([#201](https://github.com/verygoodplugins/whatsapp-mcp/issues/201)) ([65751f1](https://github.com/verygoodplugins/whatsapp-mcp/commit/65751f1ceb32b5db1f421c9b6f73f244de6be2fc))
* **bridge:** add outbound webhook opt-out ([#204](https://github.com/verygoodplugins/whatsapp-mcp/issues/204)) ([a9be700](https://github.com/verygoodplugins/whatsapp-mcp/commit/a9be7001db482c89193c73f0eff620d16883f1c3))
* **bridge:** persist chat read state from read receipts + history-sync backfill ([#155](https://github.com/verygoodplugins/whatsapp-mcp/issues/155)) ([a677828](https://github.com/verygoodplugins/whatsapp-mcp/commit/a677828a180b8ad0bccec83ae81b6471921eac87))
* optional caption on send_file ([#193](https://github.com/verygoodplugins/whatsapp-mcp/issues/193)) ([21df01f](https://github.com/verygoodplugins/whatsapp-mcp/commit/21df01f45afd36b379e00d250974ffb82a1542a3))


### Bug Fixes

* harden read-state observe/act after [#155](https://github.com/verygoodplugins/whatsapp-mcp/issues/155) and [#201](https://github.com/verygoodplugins/whatsapp-mcp/issues/201) ([#203](https://github.com/verygoodplugins/whatsapp-mcp/issues/203)) ([f0892be](https://github.com/verygoodplugins/whatsapp-mcp/commit/f0892beb1dcc23273f85604d287aa741c3fd92a7))

## [0.5.1](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.5.0...v0.5.1) (2026-08-08)


### Bug Fixes

* **deps:** preserve Intel macOS cryptography installs ([#188](https://github.com/verygoodplugins/whatsapp-mcp/issues/188)) ([3ed0538](https://github.com/verygoodplugins/whatsapp-mcp/commit/3ed0538b84ae7ba79613d26a22c6b7be702f647f))

## [0.5.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.4.2...v0.5.0) (2026-08-08)


### Features

* **bridge:** add on-demand history sync for a single chat ([#168](https://github.com/verygoodplugins/whatsapp-mcp/issues/168)) ([43afd2e](https://github.com/verygoodplugins/whatsapp-mcp/commit/43afd2ef77aa161ae353cc0d4c318bfd4f071808))
* **bridge:** configurable linked-device name via WHATSAPP_DEVICE_NAME ([#157](https://github.com/verygoodplugins/whatsapp-mcp/issues/157)) ([eb0565d](https://github.com/verygoodplugins/whatsapp-mcp/commit/eb0565de3e123e23e9fcc28a308d34898f0c7d77)), closes [#156](https://github.com/verygoodplugins/whatsapp-mcp/issues/156)
* **mcp:** add @-mention support to send_message ([#190](https://github.com/verygoodplugins/whatsapp-mcp/issues/190)) ([30d2bdb](https://github.com/verygoodplugins/whatsapp-mcp/commit/30d2bdb6947fd87ca21efbe43ae7bfd3c4781ea6))

## [0.4.2](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.4.1...v0.4.2) (2026-08-05)


### Bug Fixes

* **bridge:** authenticate outbound webhook POSTs ([e5f1a9a](https://github.com/verygoodplugins/whatsapp-mcp/commit/e5f1a9aef5c78198ad27d52d40d4513d3b7e0e2f))
* **bridge:** bump whatsmeow for client compatibility ([#182](https://github.com/verygoodplugins/whatsapp-mcp/issues/182)) ([5470342](https://github.com/verygoodplugins/whatsapp-mcp/commit/54703427c5ab25510661cd1bef6f91c49c04f4c5))
* **bridge:** forward native WhatsApp activation metadata ([#173](https://github.com/verygoodplugins/whatsapp-mcp/issues/173)) ([afd2c7a](https://github.com/verygoodplugins/whatsapp-mcp/commit/afd2c7a0a0eba52d7837d02fb7293c662918dde6))
* **bridge:** preserve original timestamp on retry-redelivered messages ([#149](https://github.com/verygoodplugins/whatsapp-mcp/issues/149)) ([bb55a54](https://github.com/verygoodplugins/whatsapp-mcp/commit/bb55a54e36619f4df3cab3fd433cb151b7483d0d))
* exit orphaned stdio MCP servers on parent death ([#177](https://github.com/verygoodplugins/whatsapp-mcp/issues/177)) ([8cc0ecd](https://github.com/verygoodplugins/whatsapp-mcp/commit/8cc0ecd14a949f2c48482086e25a233955390e82))

## [0.4.1](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.4.0...v0.4.1) (2026-06-26)


### Bug Fixes

* **mcp:** resolve bridge token from whatsmeow db path ([000b8e7](https://github.com/verygoodplugins/whatsapp-mcp/commit/000b8e73bea952455180c1914f5e77582568b40a)), closes [#142](https://github.com/verygoodplugins/whatsapp-mcp/issues/142)

## [0.4.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.3.0...v0.4.0) (2026-06-26)


### Features

* **bridge:** add support for stickers ([#110](https://github.com/verygoodplugins/whatsapp-mcp/issues/110)) ([f7f475c](https://github.com/verygoodplugins/whatsapp-mcp/commit/f7f475c8ace0d991bea82bea3c75fa4772ae193c))
* **bridge:** forward reaction webhook events ([#129](https://github.com/verygoodplugins/whatsapp-mcp/issues/129)) ([22a03c2](https://github.com/verygoodplugins/whatsapp-mcp/commit/22a03c271ce4f1db19a4c9ff0a46a5770ce7cdff))
* capture inbound reactions and add /api/react endpoint ([#108](https://github.com/verygoodplugins/whatsapp-mcp/issues/108)) ([a7dc663](https://github.com/verygoodplugins/whatsapp-mcp/commit/a7dc663f1ef9c0bb8044304abaf6f1dbee857059)), closes [#106](https://github.com/verygoodplugins/whatsapp-mcp/issues/106)
* **mcp:** support http and sse transports via env var ([#112](https://github.com/verygoodplugins/whatsapp-mcp/issues/112)) ([0a9ba2b](https://github.com/verygoodplugins/whatsapp-mcp/commit/0a9ba2b1f1325b805a6c6b3dac6f0e384aae04ae))


### Bug Fixes

* **bridge:** bump whatsmeow so WhatsApp accepts new device pairing ([#128](https://github.com/verygoodplugins/whatsapp-mcp/issues/128)) ([715be9d](https://github.com/verygoodplugins/whatsapp-mcp/commit/715be9dcfea2edd6d65b59565aa88123a7876353))
* **bridge:** extract text from Template, Button, Interactive, and List messages ([#134](https://github.com/verygoodplugins/whatsapp-mcp/issues/134)) ([d5db52e](https://github.com/verygoodplugins/whatsapp-mcp/commit/d5db52e49633e8e3f08bb24c79d00dcebf0ee535))
* **bridge:** fall back to local whatsmeow_contacts for chat name resolution ([#135](https://github.com/verygoodplugins/whatsapp-mcp/issues/135)) ([37df5b3](https://github.com/verygoodplugins/whatsapp-mcp/commit/37df5b3d895d0b66104543e1649f26ae0b00f2b8))
* **bridge:** keep CDN auth tokens in directPath to fix 403 media downloads ([#132](https://github.com/verygoodplugins/whatsapp-mcp/issues/132)) ([1b67982](https://github.com/verygoodplugins/whatsapp-mcp/commit/1b67982c3a4e51dfbb802802a859739a76039706))
* escape monitor-script shell vars in launchd installer ([#130](https://github.com/verygoodplugins/whatsapp-mcp/issues/130)) ([c758f5f](https://github.com/verygoodplugins/whatsapp-mcp/commit/c758f5f3d88a591e116a6af49f41f07965a9c450))


### Performance Improvements

* **bridge:** index messages(chat_jid) to speed up LID migration ([#144](https://github.com/verygoodplugins/whatsapp-mcp/issues/144)) ([9c6fa66](https://github.com/verygoodplugins/whatsapp-mcp/commit/9c6fa6679e990dcceb12fc80d95bfc3cfce4cca1))


### Documentation

* make AGENTS.md canonical and fix FORWARD_SELF default ([#127](https://github.com/verygoodplugins/whatsapp-mcp/issues/127)) ([8c92254](https://github.com/verygoodplugins/whatsapp-mcp/commit/8c9225450ffd06f6db44445fa3007a4796d04839))
* **readme:** add demo video overview ([#122](https://github.com/verygoodplugins/whatsapp-mcp/issues/122)) ([11672a3](https://github.com/verygoodplugins/whatsapp-mcp/commit/11672a3407f57060cf5efa720a90c9d165fee462))

## [0.3.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.2.1...v0.3.0) (2026-06-03)


### Features

* **bridge:** add macOS launchd installer ([#116](https://github.com/verygoodplugins/whatsapp-mcp/issues/116)) ([9b2cb8a](https://github.com/verygoodplugins/whatsapp-mcp/commit/9b2cb8ad3e9e1742fc6ac4714ceb5c4a72fb74e3))
* persist inbound quoted_message_id and add reply support to /api/send ([#109](https://github.com/verygoodplugins/whatsapp-mcp/issues/109)) ([f72d352](https://github.com/verygoodplugins/whatsapp-mcp/commit/f72d35220153dcd8b1fc2dfc645447cf0796271c)), closes [#107](https://github.com/verygoodplugins/whatsapp-mcp/issues/107)


### Bug Fixes

* **bridge:** handle ProtocolMessage_REVOKE (delete-for-everyone) events ([#99](https://github.com/verygoodplugins/whatsapp-mcp/issues/99)) ([7f4ec42](https://github.com/verygoodplugins/whatsapp-mcp/commit/7f4ec42c455d1716e901b6262a9ff7e3af437b6a))
* **mcp:** deduplicate contact chat results ([da543ce](https://github.com/verygoodplugins/whatsapp-mcp/commit/da543ce14349e5f8f3eb3e8b6ee0df1ce284dac8))
* **mcp:** serialize message context result ([ebb1e07](https://github.com/verygoodplugins/whatsapp-mcp/commit/ebb1e07d8c22ccd62ac1b4dad7b67da7d63c50da))


### Documentation

* **readme:** document app state recovery ([#117](https://github.com/verygoodplugins/whatsapp-mcp/issues/117)) ([040f9e1](https://github.com/verygoodplugins/whatsapp-mcp/commit/040f9e11054fd0d5c1fc9e0ad690111bacca1447))

## [0.2.1](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.2.0...v0.2.1) (2026-05-14)


### Bug Fixes

* **bridge:** log send caller identity ([#96](https://github.com/verygoodplugins/whatsapp-mcp/issues/96)) ([c81947c](https://github.com/verygoodplugins/whatsapp-mcp/commit/c81947cbd4235e827637961b7ec53b47725d5a65))
* **bridge:** pass message store when sending messages ([#91](https://github.com/verygoodplugins/whatsapp-mcp/issues/91)) ([423ada9](https://github.com/verygoodplugins/whatsapp-mcp/commit/423ada9cd3432fcde79bb388d527a62cd5e8f696))
* **bridge:** set FileName and detect MIME for document sends ([#95](https://github.com/verygoodplugins/whatsapp-mcp/issues/95)) ([af18908](https://github.com/verygoodplugins/whatsapp-mcp/commit/af18908225767213bfedf970feb68f9a9bd79182))
* **ci:** make dependabot auto-approve non-fatal ([#65](https://github.com/verygoodplugins/whatsapp-mcp/issues/65)) ([ea0dfb1](https://github.com/verygoodplugins/whatsapp-mcp/commit/ea0dfb179ac0f68815e5a4b6b96058342590c8bd))
* send and track disappearing-message settings correctly ([#82](https://github.com/verygoodplugins/whatsapp-mcp/issues/82)) ([b250409](https://github.com/verygoodplugins/whatsapp-mcp/commit/b25040985b0e72d87d091d83d0bb64ff7d78eba8))
* **server:** list_chats/get_chat error when include_last_message=False ([#79](https://github.com/verygoodplugins/whatsapp-mcp/issues/79)) ([31e03e6](https://github.com/verygoodplugins/whatsapp-mcp/commit/31e03e63ddaa5ed2b0037faa7e70cb736addf617))


### Documentation

* add contributors section and updating instructions to README ([#67](https://github.com/verygoodplugins/whatsapp-mcp/issues/67)) ([71b0c03](https://github.com/verygoodplugins/whatsapp-mcp/commit/71b0c03070bb2054f45f202590c84d943cb2e4e6))
* Update SECURITY.md with enhanced security policy ([#78](https://github.com/verygoodplugins/whatsapp-mcp/issues/78)) ([214780f](https://github.com/verygoodplugins/whatsapp-mcp/commit/214780f3d1cd4c45f04676b37913c1d60b46f445))

## [0.2.0](https://github.com/verygoodplugins/whatsapp-mcp/compare/v0.1.0...v0.2.0) (2026-04-22)


### Features

* add image media support in webhook forwarding ([#45](https://github.com/verygoodplugins/whatsapp-mcp/issues/45)) ([c5f409c](https://github.com/verygoodplugins/whatsapp-mcp/commit/c5f409c78da8b7029b418e2fa428316dad7f970b))
* **bridge:** --full-history-pair flag to request full history at pair time ([#37](https://github.com/verygoodplugins/whatsapp-mcp/issues/37)) ([2358dd5](https://github.com/verygoodplugins/whatsapp-mcp/commit/2358dd5cf8cda17110076446c73637eab23bc7c3))
* **bridge:** capture incoming WhatsApp call events ([#39](https://github.com/verygoodplugins/whatsapp-mcp/issues/39)) ([197a0c9](https://github.com/verygoodplugins/whatsapp-mcp/commit/197a0c9de304b762db3e3a7fb98d9dd4ce510f74))


### Bug Fixes

* **bridge:** auto-download runs after StoreMessage to avoid lookup race ([#41](https://github.com/verygoodplugins/whatsapp-mcp/issues/41)) ([0c267f5](https://github.com/verygoodplugins/whatsapp-mcp/commit/0c267f5f0834138f54d7e2d731ffbd8f8deb5929))
* **bridge:** handle StreamReplaced event to recover from session conflicts ([#27](https://github.com/verygoodplugins/whatsapp-mcp/issues/27)) ([0cd6475](https://github.com/verygoodplugins/whatsapp-mcp/commit/0cd647560705acbbb3d46b236e1e09df7b20ceee))
* **bridge:** include message ID in media filenames to prevent same-second collisions ([#40](https://github.com/verygoodplugins/whatsapp-mcp/issues/40)) ([1e819c1](https://github.com/verygoodplugins/whatsapp-mcp/commit/1e819c1d67d7ed087ab3298253f4f987cd3e48e9))
* **bridge:** resolve [@lid](https://github.com/lid) sender to phone JID in webhook payload ([#56](https://github.com/verygoodplugins/whatsapp-mcp/issues/56)) ([746fca0](https://github.com/verygoodplugins/whatsapp-mcp/commit/746fca03297438f12b53ad3df4d33a6200773a05))
* **bridge:** surface image/video/document captions in extractTextContent ([#42](https://github.com/verygoodplugins/whatsapp-mcp/issues/42)) ([fbb3f28](https://github.com/verygoodplugins/whatsapp-mcp/commit/fbb3f283f0296a5f7e4aaf72eec2b99853de41b8))
* **mcp:** match messages by both phone number and LID via whatsmeow_lid_map ([#43](https://github.com/verygoodplugins/whatsapp-mcp/issues/43)) ([04c8755](https://github.com/verygoodplugins/whatsapp-mcp/commit/04c875568424a125b3e824ba094427f8d899d7c3))
* **mcp:** resolve contacts via whatsmeow store with LID → phone fallback ([#30](https://github.com/verygoodplugins/whatsapp-mcp/issues/30)) ([b9b0175](https://github.com/verygoodplugins/whatsapp-mcp/commit/b9b0175e6475d5402feedc190f44758045985992))
* pin `anyio<4.9` to avoid cancel scope regression ([#44](https://github.com/verygoodplugins/whatsapp-mcp/issues/44)) ([627db67](https://github.com/verygoodplugins/whatsapp-mcp/commit/627db6746076108ba4ca370ff3f95420ccbb30ef))
* security hardening for LAN exposure and Unicode search ([#55](https://github.com/verygoodplugins/whatsapp-mcp/issues/55)) ([8097f39](https://github.com/verygoodplugins/whatsapp-mcp/commit/8097f39dd4a19edd2ebab52d086704b528019005))


### Documentation

* add ROADMAP, AGENTS, CONTRIBUTING, CODEOWNERS, issue/PR templates ([#47](https://github.com/verygoodplugins/whatsapp-mcp/issues/47)) ([c2e4f5b](https://github.com/verygoodplugins/whatsapp-mcp/commit/c2e4f5b22cc3de42b4850222d3cc3ebfa4efbd14))
* document WHATSMEOW_DB_PATH env var ([#51](https://github.com/verygoodplugins/whatsapp-mcp/issues/51)) ([c24d151](https://github.com/verygoodplugins/whatsapp-mcp/commit/c24d151c9ebe07c052fa1e3a3662c10795747280))
* update remaining "go run main.go" references to "go run ." ([#50](https://github.com/verygoodplugins/whatsapp-mcp/issues/50)) ([53e1ca7](https://github.com/verygoodplugins/whatsapp-mcp/commit/53e1ca7dd2a470fd5f947f22ee667753cf7e6be6))

## 0.1.0 (2026-03-02)

### Added

**Go Bridge:**

- `/api/typing` endpoint - Send typing indicators to chats
- `/api/health` endpoint - Check WhatsApp connection status
- Webhook system for incoming messages (`webhook.go`)
  - Configurable via `WEBHOOK_URL` environment variable
  - Includes quoted message info (reply context)
  - `FORWARD_SELF` option to include self-sent messages
- Auto-download of media files when messages arrive
- Quoted message extraction (reply-to context: ID, sender, content)
- Connection status checks before API operations
- HTTP server timeouts for stability (read: 30s, write: 60s, idle: 120s)

**Python MCP Server:**

- `get_contact` tool - Resolve phone number to contact name
- `sender_display` field in messages - Shows "Name (phone)" format
- `sender_phone` field - Extracted phone number from JID
- Environment variable configuration (`WHATSAPP_DB_PATH`, `WHATSAPP_API_URL`)
- Test suite with pytest (8 tests)
- `sort_by` parameter for `list_messages` ("newest" or "oldest")
- Increased default limits (20 → 50 messages/chats)
- Maximum limits (500 messages, 200 chats)

**Infrastructure:**

- CI/CD pipeline with GitHub Actions (lint, build, test)
- Release Please workflow for automated release PRs/tags/changelog (`.github/workflows/release-please.yml`)
- Manual fallback release workflow for artifact re-publish (`.github/workflows/release.yml`)
- Version consistency check across `pyproject.toml`, `server.json`, and release tags
- Comprehensive documentation (README, CLAUDE.md)
- Maintainer release playbook (`docs/RELEASING.md`)
- Environment variable examples (`.env.example`)

### Fixed

- Go compilation errors from whatsmeow API changes (added `context.Background()`)
- Media filename consistency - now uses message timestamp instead of download time
- Startup migration now consolidates legacy `@lid` chat/message rows into mapped phone JIDs (`@s.whatsapp.net`) to prevent split chat history
- golangci.yml configuration (removed deprecated linters)
- Python linting issues (185 errors fixed)
- Trailing whitespace in SQL queries

### Changed

- Upgraded whatsmeow to latest version (v0.0.0-20260107124630)
- Upgraded Go linting pipeline to golangci-lint v2 (CI action + v2 config schema)
- Modernized Python type hints (`Optional[str]` → `str | None`)
- Improved docstrings with date format examples
- Media download uses message timestamp for consistent filenames
- Refactored `send_message` to use unified `recipient` parameter
- Adopted Release Please for automated versioning/changelog ([`#15`](https://github.com/verygoodplugins/whatsapp-mcp/issues/15)) ([6d45958](https://github.com/verygoodplugins/whatsapp-mcp/commit/6d45958139effa3079ff27a9708d400f89ba9ddf))

### Removed

- Unused `package.json` from Go bridge (was for wrangler, not needed)
- Compiled binary from git tracking

---

## Fork History

This project is a fork of [lharries/whatsapp-mcp](https://github.com/lharries/whatsapp-mcp), originally created by [Luke Harries](https://github.com/lharries) in 2024.

The original repository was last updated in April 2025. This fork by [Very Good Plugins](https://verygoodplugins.com) continues active development with bug fixes, new features, and MCP registry publication.
