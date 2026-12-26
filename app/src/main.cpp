#include "desktop_item.h"
#include "omamox_controller.h"
#include "terminal_item.h"
#include "theme_manager.h"

#include <QGuiApplication>
#include <QQmlApplicationEngine>
#include <QQmlContext>
#include <QQuickStyle>

int main(int argc, char* argv[]) {
    QGuiApplication app(argc, argv);
    app.setApplicationName(QStringLiteral("Omamox"));
    app.setOrganizationName(QStringLiteral("Omarchy"));
    app.setDesktopFileName(QStringLiteral("virtual-omarchy"));

    QQuickStyle::setStyle(QStringLiteral("Basic"));

    Q_INIT_RESOURCE(qml);
    qmlRegisterType<omamox::TerminalItem>("Omamox", 1, 0, "TerminalView");
    qmlRegisterType<omamox::DesktopItem>("Omamox", 1, 0, "DesktopView");

    omamox::ThemeManager theme;
    omamox::OmamoxController controller;

    QQmlApplicationEngine engine;
    engine.rootContext()->setContextProperty(QStringLiteral("Theme"), &theme);
    engine.rootContext()->setContextProperty(QStringLiteral("App"), &controller);

    const QUrl url(QStringLiteral("qrc:/Omamox/Main.qml"));
    QObject::connect(
        &engine,
        &QQmlApplicationEngine::objectCreationFailed,
        &app,
        []() { QCoreApplication::exit(1); },
        Qt::QueuedConnection);

    engine.load(url);
    return app.exec();
}
