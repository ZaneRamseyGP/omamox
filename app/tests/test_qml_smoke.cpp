#include "desktop_item.h"
#include "omamox_controller.h"
#include "terminal_item.h"
#include "theme_manager.h"

#include <QQmlApplicationEngine>
#include <QQmlContext>
#include <QQmlError>
#include <QQuickStyle>
#include <QQuickWindow>
#include <QTemporaryDir>
#include <QtTest/QtTest>

using namespace omamox;

class TestQmlSmoke : public QObject {
    Q_OBJECT

private slots:
    void loadsMainWindowOffscreenWithoutWarnings() {
        QQuickStyle::setStyle(QStringLiteral("Basic"));
        Q_INIT_RESOURCE(qml);
        qmlRegisterType<TerminalItem>("Omamox", 1, 0, "TerminalView");
        qmlRegisterType<DesktopItem>("Omamox", 1, 0, "DesktopView");

        QTemporaryDir tmp;
        QVERIFY(tmp.isValid());

        ThemeManager theme;
        OmamoxController controller(tmp.filePath(QStringLiteral("hosts.json")), /*autoStartPolling=*/false);

        QQmlApplicationEngine engine;
        QList<QQmlError> warnings;
        QObject::connect(&engine, &QQmlApplicationEngine::warnings, &engine, [&](const QList<QQmlError>& w) {
            warnings.append(w);
        });

        engine.rootContext()->setContextProperty(QStringLiteral("Theme"), &theme);
        engine.rootContext()->setContextProperty(QStringLiteral("App"), &controller);

        engine.load(QUrl(QStringLiteral("qrc:/Omamox/Main.qml")));

        if (!warnings.isEmpty()) {
            for (const auto& e : warnings) {
                qWarning() << "QML warning:" << e.toString();
            }
        }
        QVERIFY2(warnings.isEmpty(), "Expected zero QML warnings/errors");
        QCOMPARE(engine.rootObjects().size(), 1);

        auto* win = qobject_cast<QQuickWindow*>(engine.rootObjects().first());
        QVERIFY(win != nullptr);
        QCOMPARE(win->width(), 1280);
        QCOMPARE(win->height(), 820);

        // Verify live Omarchy theme update propagates reactively to QML ApplicationWindow
        QVERIFY(theme.loadFromColorsToml(QStringLiteral("background = \"#282828\"\nforeground = \"#ebdbb2\"\naccent = \"#fabd2f\"\n")));
        emit theme.themeChanged();
        QCoreApplication::processEvents();
        QCOMPARE(win->color(), QColor(QStringLiteral("#282828")));
    }
};

QTEST_MAIN(TestQmlSmoke)
#include "test_qml_smoke.moc"
