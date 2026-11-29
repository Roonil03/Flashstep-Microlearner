import 'dart:convert';
import 'dart:io';

import 'package:drift/native.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

import 'package:frontend/core/storage/app_database.dart' as db;
import 'package:frontend/core/storage/session_storage.dart';
import 'package:frontend/features/decks/data/data_sync_service.dart';
import 'package:frontend/features/decks/data/sync_metadata_store.dart';
import 'package:frontend/features/decks/data/sync_status.dart';

class SplitTestStorage extends SessionStorage {
  DateTime? lastSync;
  @override
  Future<String?> readToken() async => 'test-token';
  @override
  Future<String?> readUserId() async => 'test-user';
  @override
  Future<void> writeLastSyncAt(DateTime time, {String? userId}) async {
    lastSync = time;
  }
}

const stamp = '2026-01-01T00:00:00Z';

Map<String, dynamic> remoteDeck(String id, String description) => {
  'id': id,
  'user_id': 'test-user',
  'title': id,
  'description': description,
  'created_at': stamp,
  'updated_at': stamp,
  'version': 2,
};

Map<String, dynamic> remoteCard(String id, int page) => {
  'id': '$id-card-$page',
  'deck_id': id,
  'front': 'legacy front $id $page',
  'back': 'legacy back $id $page',
  'created_at': stamp,
  'updated_at': stamp,
  'version': 2,
  'is_deleted': page == 1,
};

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  for (final splitAfterPage in [false, true]) {
    test(
      splitAfterPage
          ? 'a later 413 restarts smaller groups before cleanup and caching'
          : 'legacy descriptions split within bounds and keep every card page',
      () async {
        final database = db.AppDatabase.forTesting(NativeDatabase.memory());
        final directory = await Directory.systemTemp.createTemp('sync-split-');
        final metadata = SyncMetadataStore(directory: directory);
        final storage = SplitTestStorage();
        final status = SyncStatusNotifier();
        final ids = splitAfterPage ? ['a', 'b'] : ['a', 'b', 'c', 'd'];
        final description = splitAfterPage ? 'legacy' : 'd' * (3 << 20);
        final fetches = <({List<String> ids, String? cursor})>[];
        var manifestCalls = 0;
        final transport = MockClient((request) async {
          expect(request.url.origin, 'https://configured.example');
          expect(request.headers['Authorization'], 'Bearer test-token');
          if (request.url.path.endsWith('/sync/manifest')) {
            manifestCalls++;
            return http.Response(
              jsonEncode({
                'decks': [
                  for (final id in ids) {'id': id, 'fingerprint': 'fp-$id'},
                ],
                'next_cursor': null,
                'reconciliation_version': 1,
              }),
              200,
            );
          }
          expect(request.url.path, '/api/v1/sync/fetch');
          final body = jsonDecode(request.body) as Map<String, dynamic>;
          final selected = (body['deck_ids'] as List).cast<String>();
          final cursor = body['cursor'] as String?;
          fetches.add((ids: selected, cursor: cursor));
          expect(selected.length, inInclusiveRange(1, 25));
          if (selected.length > 1 && (!splitAfterPage || cursor != null)) {
            return http.Response('{"code":"paginated_sync_required"}', 413);
          }
          final secondPage = cursor != null;
          return http.Response(
            jsonEncode({
              'decks': [for (final id in selected) remoteDeck(id, description)],
              'cards': [
                for (final id in selected) remoteCard(id, secondPage ? 1 : 0),
              ],
              'next_cursor': secondPage ? null : 'second-${selected.join(',')}',
              'missing_deck_ids': <String>[],
              'reconciliation_version': 1,
            }),
            200,
          );
        });
        final service = DeckSyncService(
          database: database,
          storage: storage,
          metadata: metadata,
          client: transport,
          baseUrl: 'https://configured.example/api/v1',
          status: status,
        );
        addTearDown(() async {
          service.dispose();
          transport.close();
          status.dispose();
          await database.close();
          await directory.delete(recursive: true);
        });
        final time = DateTime.parse(stamp);
        for (final id in ids) {
          await database
              .into(database.decks)
              .insert(
                db.DecksCompanion.insert(
                  id: id,
                  userId: 'test-user',
                  title: 'old',
                  createdAt: time,
                  updatedAt: time,
                ),
              );
          await database
              .into(database.cards)
              .insert(
                db.CardsCompanion.insert(
                  id: '$id-obsolete',
                  deckId: id,
                  front: 'old',
                  back: 'old',
                  createdAt: time,
                  updatedAt: time,
                ),
              );
        }
        final result = await service.syncNow();
        expect(result.success, isTrue, reason: result.message);
        expect(status.state.phase, SyncPhase.success);
        expect(storage.lastSync, isNotNull);
        final decks = await database.select(database.decks).get();
        expect(decks.length, ids.length);
        expect(
          decks.every(
            (deck) => deck.description == description && !deck.isDeleted,
          ),
          isTrue,
        );
        final cards = await database.select(database.cards).get();
        for (final id in ids) {
          expect(
            cards.singleWhere((card) => card.id == '$id-card-0').front,
            'legacy front $id 0',
          );
          expect(
            cards.singleWhere((card) => card.id == '$id-card-0').isDeleted,
            isFalse,
          );
          expect(
            cards.singleWhere((card) => card.id == '$id-card-1').isDeleted,
            isTrue,
          );
          expect(
            cards.singleWhere((card) => card.id == '$id-obsolete').isDeleted,
            isTrue,
          );
        }
        expect(await metadata.read('test-user'), {
          for (final id in ids) id: 'fp-$id',
        });
        expect(fetches.length, splitAfterPage ? 6 : 11);
        for (final id in ids) {
          final singletonPages =
              fetches
                  .where(
                    (fetch) => fetch.ids.length == 1 && fetch.ids.single == id,
                  )
                  .toList();
          expect(singletonPages.map((fetch) => fetch.cursor), [
            null,
            'second-$id',
          ]);
        }
        final before = fetches.length;
        expect((await service.syncNow()).success, isTrue);
        expect(manifestCalls, 2);
        expect(
          fetches.length,
          before,
          reason: 'completed fingerprints should avoid another download',
        );
      },
    );
  }

  test(
    'singleton 413 stops without retrying or discarding local work',
    () async {
      final database = db.AppDatabase.forTesting(NativeDatabase.memory());
      final directory = await Directory.systemTemp.createTemp(
        'sync-singleton-',
      );
      final metadata = SyncMetadataStore(directory: directory);
      final storage = SplitTestStorage();
      final status = SyncStatusNotifier();
      final time = DateTime.parse(stamp);
      await database
          .into(database.decks)
          .insert(
            db.DecksCompanion.insert(
              id: 'a',
              userId: 'test-user',
              title: 'local',
              createdAt: time,
              updatedAt: time,
            ),
          );
      await database
          .into(database.cards)
          .insert(
            db.CardsCompanion.insert(
              id: 'local-card',
              deckId: 'a',
              front: 'retained',
              back: 'answer',
              createdAt: time,
              updatedAt: time,
            ),
          );
      await metadata.write('test-user', {'a': 'old-fingerprint'});
      var fetches = 0;
      final transport = MockClient((request) async {
        if (request.url.path.endsWith('/sync/manifest')) {
          return http.Response(
            jsonEncode({
              'decks': [
                {'id': 'a', 'fingerprint': 'new-fingerprint'},
              ],
              'next_cursor': null,
              'reconciliation_version': 1,
            }),
            200,
          );
        }
        fetches++;
        expect(jsonDecode(request.body)['deck_ids'], ['a']);
        return http.Response('{"error":"use paginated sync"}', 413);
      });
      final service = DeckSyncService(
        database: database,
        storage: storage,
        metadata: metadata,
        client: transport,
        baseUrl: 'https://configured.example/api/v1',
        status: status,
      );
      addTearDown(() async {
        service.dispose();
        transport.close();
        status.dispose();
        await database.close();
        await directory.delete(recursive: true);
      });
      final result = await service.syncNow();
      expect(result.success, isFalse);
      expect(result.statusCode, 413);
      expect(status.state.phase, SyncPhase.failed);
      expect(fetches, 1);
      expect(storage.lastSync, isNull);
      expect(await metadata.read('test-user'), {'a': 'old-fingerprint'});
      final card = await database.select(database.cards).getSingle();
      expect(card.front, 'retained');
      expect(card.isDeleted, isFalse);
    },
  );
}
