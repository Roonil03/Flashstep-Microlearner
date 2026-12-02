import 'package:drift/native.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;

import 'package:frontend/core/network/api_client.dart';
import 'package:frontend/core/network/api_errors.dart';
import 'package:frontend/core/network/providers.dart';
import 'package:frontend/core/storage/app_database.dart';
import 'package:frontend/core/storage/database_provider.dart';
import 'package:frontend/core/storage/session_storage.dart';
import 'package:frontend/features/analytics/data/analytics_repository.dart';
import 'package:frontend/features/decks/data/data_sync_service.dart';
import 'package:frontend/features/decks/data/deck_repository.dart';

class TestSessionStorage extends SessionStorage {
  @override
  Future<String?> readToken() async => 'test-token';

  @override
  Future<String?> readUserId() async => 'test-user';
}

class RecordingApiClient extends ApiClient {
  RecordingApiClient() : super(baseUrl: 'https://configured.example/api/v1');

  final requests = <Uri>[];

  @override
  Future<http.Response> request(
    String method,
    String path, {
    Map<String, String>? queryParameters,
    Map<String, String> headers = const {},
    String? body,
    http.Client? transport,
  }) async {
    requests.add(uri(path, queryParameters: queryParameters));
    expect(headers['Authorization'], 'Bearer test-token');
    return http.Response('{"error":"Unauthorized"}', 401);
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test(
    'paged public browsing keeps its configured origin and cursor',
    () async {
      final database = AppDatabase.forTesting(NativeDatabase.memory());
      addTearDown(database.close);
      final api = RecordingApiClient();
      final repository = DeckRepository(
        database: database,
        storage: TestSessionStorage(),
        apiClient: api,
      );
      await expectLater(
        repository.fetchPublicDeckPage(
          query: '  shared & public ',
          cursor: 'a+b/=',
        ),
        throwsA(isA<ApiRequestException>()),
      );
      expect(api.requests.single.origin, 'https://configured.example');
      expect(api.requests.single.path, '/api/v1/decks/public');
      expect(api.requests.single.queryParameters, {
        'paged': 'true',
        'limit': '25',
        'search': 'shared & public',
        'cursor': 'a+b/=',
      });
    },
  );

  test(
    'auth, public decks, analytics and sync use the configured provider',
    () async {
      final database = AppDatabase.forTesting(NativeDatabase.memory());
      final api = RecordingApiClient();
      final container = ProviderContainer(
        overrides: [
          appDatabaseProvider.overrideWithValue(database),
          apiClientProvider.overrideWithValue(api),
          sessionStorageProvider.overrideWithValue(TestSessionStorage()),
        ],
      );
      addTearDown(() async {
        container.dispose();
        await database.close();
      });

      expect(
        await container.read(authApiProvider).validateToken('test-token'),
        isFalse,
      );
      final decks = container.read(deckRepositoryProvider);
      await expectLater(
        decks.fetchPublicDecks('shared & public'),
        throwsA(isA<ApiRequestException>()),
      );
      await expectLater(
        decks.downloadPublicDeck('source-id'),
        throwsA(isA<ApiRequestException>()),
      );
      await expectLater(
        container
            .read(analyticsRepositoryProvider)
            .fetchDashboard(rangeDays: 30),
        throwsA(isA<AnalyticsLoadException>()),
      );
      final sync = await container.read(deckSyncServiceProvider).syncNow();
      expect(sync.statusCode, 401);

      expect(api.requests.map((request) => request.origin).toSet(), {
        'https://configured.example',
      });
      expect(api.requests.map((request) => request.path), [
        '/api/v1/me',
        '/api/v1/decks/public',
        '/api/v1/decks/source-id/download',
        '/api/v1/analytics/dashboard',
        '/api/v1/sync/manifest',
      ]);
      expect(api.requests[1].queryParameters['search'], 'shared & public');
      expect(api.requests[3].queryParameters['range_days'], '30');
    },
  );
}
