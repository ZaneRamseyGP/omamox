#include "api_client.h"
#include "host_store.h"
#include "theme_manager.h"

#include <QDir>
#include <QFileInfo>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QTemporaryDir>
#include <QtTest/QtTest>
#include <sys/stat.h>

using namespace omamox;

class TestThemeHost : public QObject {
    Q_OBJECT

private slots:
    void parseDarkColorsToml() {
        ThemeManager tm;
        const QString toml = QStringLiteral(R"(
            accent = "#7aa2f7"
            foreground = "#c0caf5"
            background = "#1a1b26"
            color1 = "#f7768e"
            color2 = "#9ece6a"
            color3 = "#e0af68"
            color4 = "#7aa2f7"
            color8 = "#565f89"
        )");
        QVERIFY(tm.loadFromColorsToml(toml, false));
        QVERIFY(!tm.isLight());
        QCOMPARE(tm.background(), QColor(QStringLiteral("#1a1b26")));
        QCOMPARE(tm.foreground(), QColor(QStringLiteral("#c0caf5")));
        QCOMPARE(tm.accent(), QColor(QStringLiteral("#7aa2f7")));
        QCOMPARE(tm.green(), QColor(QStringLiteral("#9ece6a")));
        QCOMPARE(tm.red(), QColor(QStringLiteral("#f7768e")));
        QCOMPARE(tm.muted(), QColor(QStringLiteral("#565f89")));
        QCOMPARE(tm.ansiPalette().at(2), QColor(QStringLiteral("#9ece6a")));
    }

    void parseLightColorsTomlAndMonochromeGreen() {
        ThemeManager tm;
        const QString toml = QStringLiteral(R"(
            mode = "light"
            background = "#eff1f5"
            foreground = "#4c4f69"
            accent = "#fe640b"
            color2 = "#fe640b"
        )");
        QVERIFY(tm.loadFromColorsToml(toml, false));
        QVERIFY(tm.isLight());
        QCOMPARE(tm.background(), QColor(QStringLiteral("#eff1f5")));
        // Non-green monochrome color2 must fall back to legible status green
        QVERIFY(tm.green() != tm.accent());
        QCOMPARE(tm.green(), QColor(QStringLiteral("#34c759")));
    }

    void hostStoreCorruptFilePreserved() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("omamox/hosts.json"));
        QVERIFY(QDir().mkpath(QFileInfo(cfgPath).dir().absolutePath()));

        const QByteArray broken = "{ \"hosts\": [ { \"name\": \"prod\", \"token\": \"keep-me\" ";
        {
            QFile f(cfgPath);
            QVERIFY(f.open(QIODevice::WriteOnly | QIODevice::Truncate));
            QCOMPARE(f.write(broken), broken.size());
        }

        HostStore store(cfgPath);
        QVERIFY(store.isCorrupt());
        QVERIFY(!store.lastError().isEmpty());
        QCOMPARE(store.hosts().size(), 1);
        QVERIFY(store.hosts().first().isLocal);

        // Saving must refuse to overwrite the corrupt file
        QVERIFY(!store.save());
        QVERIFY(!store.lastError().isEmpty());

        QFile after(cfgPath);
        QVERIFY(after.open(QIODevice::ReadOnly));
        QCOMPARE(after.readAll(), broken);
    }

    void hostStorePersistenceAndMode0600() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString cfgPath = tmp.filePath(QStringLiteral("omamox/hosts.json"));

        HostStore store(cfgPath);
        QCOMPARE(store.hosts().size(), 1);
        QVERIFY(store.hosts().first().isLocal);

        const HostConfig remote = store.addRemoteHost(
            QStringLiteral("DevHost"),
            QStringLiteral("https://devhost.tail32f559.ts.net/"),
            QStringLiteral("secret-bearer-token"),
            true);
        QCOMPARE(remote.url, QStringLiteral("https://devhost.tail32f559.ts.net"));
        QVERIFY(store.selectHost(remote.id));
        QVERIFY(store.save());

        // Check strict 0600 permissions
        struct stat st{};
        QCOMPARE(::stat(cfgPath.toLocal8Bit().constData(), &st), 0);
        QCOMPARE(st.st_mode & 0777, mode_t(0600));

        // Reload in fresh HostStore
        HostStore reloaded(cfgPath);
        QCOMPARE(reloaded.hosts().size(), 2);
        QCOMPARE(reloaded.activeHostId(), remote.id);
        QCOMPARE(reloaded.activeHost().name, QStringLiteral("DevHost"));
        QCOMPARE(reloaded.activeHost().token, QStringLiteral("secret-bearer-token"));
        QVERIFY(reloaded.activeHost().useTailscaleSsh);

        // Cannot remove local host; can remove remote host
        QVERIFY(!reloaded.removeHost(QStringLiteral("local")));
        QVERIFY(reloaded.removeHost(remote.id));
        QCOMPARE(reloaded.hosts().size(), 1);
        QCOMPARE(reloaded.activeHostId(), QStringLiteral("local"));
    }

    void apiClientParseChunkedAndContentLength() {
        const QByteArray chunked =
            "HTTP/1.1 200 OK\r\n"
            "Content-Type: application/json\r\n"
            "Transfer-Encoding: chunked\r\n"
            "\r\n"
            "10\r\n"
            "{\"hostname\":\"ok\"\r\n"
            "1\r\n"
            "}\r\n"
            "0\r\n\r\n";

        const ApiResponse r1 = ApiClient::parseHttpResponse(chunked);
        QVERIFY(r1.ok());
        QCOMPARE(r1.status, 200);
        QCOMPARE(r1.json.object().value(QStringLiteral("hostname")).toString(), QStringLiteral("ok"));

        const QByteArray errResp =
            "HTTP/1.1 404 Not Found\r\n"
            "Content-Type: application/json\r\n"
            "Content-Length: 26\r\n"
            "\r\n"
            "{\"error\":\"vm not found!!\"}";
        const ApiResponse r2 = ApiClient::parseHttpResponse(errResp);
        QVERIFY(!r2.ok());
        QCOMPARE(r2.status, 404);
        QCOMPARE(r2.error, QStringLiteral("vm not found!!"));

        // Short body under Content-Length must return an explicit error
        const QByteArray shortResp =
            "HTTP/1.1 200 OK\r\n"
            "Content-Type: application/json\r\n"
            "Content-Length: 50\r\n"
            "\r\n"
            "{\"partial\":true}";
        const ApiResponse r3 = ApiClient::parseHttpResponse(shortResp);
        QVERIFY(!r3.ok());
        QVERIFY(!r3.error.isEmpty());

        // Huge chunk size that would overflow pos + chunkSize must fail cleanly
        bool chunkOk = true;
        ApiClient::decodeChunkedBody(QByteArrayLiteral("7fffffffffffffff\r\nabc\r\n0\r\n\r\n"), &chunkOk);
        QVERIFY(!chunkOk);
    }

    void apiClientUnixSocketRoundTrip() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString sockPath = tmp.filePath(QStringLiteral("omamoxd.sock"));

        QLocalServer server;
        QVERIFY(server.listen(sockPath));

        QByteArray seenRequest;
        QObject::connect(&server, &QLocalServer::newConnection, &server, [&]() {
            QLocalSocket* conn = server.nextPendingConnection();
            QObject::connect(conn, &QLocalSocket::readyRead, conn, [conn, &seenRequest]() {
                seenRequest.append(conn->readAll());
                if (seenRequest.contains("\r\n\r\n")) {
                    const QByteArray body = "{\"hostname\":\"local-test\",\"cpu_cores\":8}";
                    const QByteArray resp =
                        "HTTP/1.1 200 OK\r\n"
                        "Content-Type: application/json\r\n"
                        "Content-Length: " + QByteArray::number(body.size()) + "\r\n"
                        "\r\n" + body;
                    // Deliberately keep connection open to verify completion on full Content-Length
                    conn->write(resp);
                    conn->flush();
                }
            });
        });

        ApiClient client;
        HostConfig localHost;
        localHost.id = QStringLiteral("local");
        localHost.name = QStringLiteral("Local");
        localHost.isLocal = true;
        client.setTarget(localHost, sockPath);

        bool gotReply = false;
        ApiResponse reply;
        client.get(QStringLiteral("/api/v1/host"), [&](const ApiResponse& r) {
            reply = r;
            gotReply = true;
        });

        QTRY_VERIFY_WITH_TIMEOUT(gotReply, 3000);
        QVERIFY(reply.ok());
        QCOMPARE(reply.json.object().value(QStringLiteral("hostname")).toString(), QStringLiteral("local-test"));
        QCOMPARE(reply.json.object().value(QStringLiteral("cpu_cores")).toInt(), 8);
        QVERIFY(seenRequest.startsWith("GET /api/v1/host HTTP/1.1\r\n"));
    }

    void apiClientDestructionAbortsInFlightWithoutCallback() {
        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());
        const QString sockPath = tmp.filePath(QStringLiteral("inflight.sock"));

        QLocalServer server;
        QVERIFY(server.listen(sockPath));
        // Server accepts connection and never replies
        QObject::connect(&server, &QLocalServer::newConnection, &server, [&]() {
            server.nextPendingConnection();
        });

        bool callbackFired = false;
        {
            ApiClient client;
            HostConfig localHost;
            localHost.id = QStringLiteral("local");
            localHost.name = QStringLiteral("Local");
            localHost.isLocal = true;
            client.setTarget(localHost, sockPath);
            client.get(QStringLiteral("/api/v1/host"), [&](const ApiResponse&) {
                callbackFired = true;
            }, 60000);
            QCoreApplication::processEvents();
        }
        QCoreApplication::processEvents();
        QVERIFY(!callbackFired);
    }
};

QTEST_MAIN(TestThemeHost)
#include "test_theme_host.moc"
